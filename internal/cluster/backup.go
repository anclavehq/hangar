package cluster

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cockroachdb/pebble"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/api/rpc"
	"github.com/anclavehq/hangar/internal/database"
)

const (
	restoreCutKey = "rstate:restore-cut"

	// backupHoldLength bounds how long a node keeps a backup staged and its chunk deletions paused
	// when the node that started the backup stops answering.
	backupHoldLength = time.Hour
)

var (
	ErrBackupBusy    = errors.New("another cluster backup is running on this node")
	errBackupUnknown = errors.New("no cluster backup with this id is running on this node")
	ErrBackupNoDir   = errors.New("a cluster backup needs an absolute destination directory")
	errNoBackupStage = errors.New("this node cannot stage a backup")

	errBackupHoldsDeletes = errors.New("a cluster backup is staging this node: chunk deletions wait until it is staged")
)

// BackupWriter stages a backup of this node while it runs, then writes it out.
type BackupWriter interface {
	// Stage takes a consistent copy of the metadata store and links every chunk, quickly enough
	// to run while chunk deletions are paused, and returns where it put them.
	Stage() (string, error)
	// Write copies a staged backup into dir as a backup of node taken at cut, then removes it.
	Write(staging, dir, cut, node string) (*rpc.BackupReport, error)
	Discard(staging string)
}

// NodeBackup is where one node wrote its part of a cluster backup, and its size.
type NodeBackup struct {
	Node       string `json:"node"`
	Dir        string `json:"dir"`
	StoreBytes int64  `json:"store_bytes"`
	ChunkBytes int64  `json:"chunk_bytes"`
	ChunkFiles int64  `json:"chunk_files"`
}

// clusterBackup is this node's part of a cluster backup. While it holds, anti-entropy and garbage
// collection delete no chunk here, so a chunk a staged record refers to is staged on the node
// that held it when the backup started, even if it moves meanwhile.
type clusterBackup struct {
	writer BackupWriter
	self   NodeID

	held atomic.Bool

	mu      sync.Mutex
	cut     string
	staging string
	expires *time.Timer
}

func (b *clusterBackup) deletesHeld() bool {
	return b != nil && b.held.Load()
}

func (b *clusterBackup) Step(step *rpc.BackupStep) (*rpc.BackupReport, error) {
	switch step.GetPhase() {
	case rpc.BackupPhase_BACKUP_HOLD:
		return &rpc.BackupReport{}, b.hold(step.GetCut())
	case rpc.BackupPhase_BACKUP_WRITE:
		return b.write(step)
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if step.GetCut() == "" || step.GetCut() != b.cut {
		return nil, errBackupUnknown
	}

	switch step.GetPhase() {
	case rpc.BackupPhase_BACKUP_STAGE:
		if b.writer == nil {
			return nil, errNoBackupStage
		}
		if b.staging != "" {
			return &rpc.BackupReport{}, nil
		}
		staging, err := b.writer.Stage()
		if err != nil {
			return nil, fmt.Errorf("stage the backup of %s: %w", b.self, err)
		}
		b.staging = staging
	case rpc.BackupPhase_BACKUP_RELEASE:
		b.held.Store(false)
	case rpc.BackupPhase_BACKUP_ABORT:
		b.discardLocked()
	}
	return &rpc.BackupReport{}, nil
}

// write copies the staged backup out without the lock: it takes as long as the data, and a new
// backup can start meanwhile.
func (b *clusterBackup) write(step *rpc.BackupStep) (*rpc.BackupReport, error) {
	b.mu.Lock()
	if step.GetCut() == "" || step.GetCut() != b.cut {
		b.mu.Unlock()
		return nil, errBackupUnknown
	}
	staging := b.staging
	b.resetLocked()
	b.mu.Unlock()

	if staging == "" {
		return nil, fmt.Errorf("the backup of %s was not staged", b.self)
	}
	report, err := b.writer.Write(staging, filepath.Join(step.GetDir(), string(b.self)), step.GetCut(), string(b.self))
	if err != nil {
		return nil, fmt.Errorf("write the backup of %s: %w", b.self, err)
	}
	return report, nil
}

func (b *clusterBackup) hold(cut string) error {
	if cut == "" {
		return errBackupUnknown
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cut != "" && b.cut != cut {
		return ErrBackupBusy
	}
	b.cut = cut
	b.held.Store(true)
	if b.expires != nil {
		b.expires.Stop()
	}
	b.expires = time.AfterFunc(backupHoldLength, func() { b.expire(cut) })
	return nil
}

func (b *clusterBackup) expire(cut string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cut == cut {
		log.Warn().Str("backup", cut).Msg("Cluster backup abandoned by the node that started it; dropping its staged copy.")
		b.discardLocked()
	}
}

func (b *clusterBackup) discardLocked() {
	if b.staging != "" && b.writer != nil {
		b.writer.Discard(b.staging)
	}
	b.resetLocked()
}

func (b *clusterBackup) resetLocked() {
	if b.expires != nil {
		b.expires.Stop()
		b.expires = nil
	}
	b.cut, b.staging = "", ""
	b.held.Store(false)
}

func (r *Runtime) SetBackupWriter(writer BackupWriter) {
	r.backup.mu.Lock()
	defer r.backup.mu.Unlock()
	r.backup.writer = writer
}

// BackupCluster backs up every node at nearly the same instant into dir/<node id> on each node's
// own filesystem. Chunk deletions pause on every node before the first one stages and resume once
// the last one has, so each staged record finds its chunks in the backup of some node. Every
// member must be up.
func (r *Runtime) BackupCluster(ctx context.Context, dir string) ([]NodeBackup, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return nil, ErrBackupNoDir
	}
	dir = filepath.Clean(dir)
	members, err := r.Cluster.membersAllUp()
	if err != nil {
		return nil, fmt.Errorf("cluster backup: %w", err)
	}
	cut, err := newBackupCut()
	if err != nil {
		return nil, err
	}

	abort := func() {
		r.backupStepAll(context.Background(), members, &rpc.BackupStep{Cut: cut, Phase: rpc.BackupPhase_BACKUP_ABORT})
	}
	for _, phase := range []rpc.BackupPhase{rpc.BackupPhase_BACKUP_HOLD, rpc.BackupPhase_BACKUP_STAGE, rpc.BackupPhase_BACKUP_RELEASE} {
		if _, err := r.backupStepAll(ctx, members, &rpc.BackupStep{Cut: cut, Phase: phase}); err != nil {
			abort()
			return nil, err
		}
	}

	reports, err := r.backupStepAll(ctx, members, &rpc.BackupStep{Cut: cut, Phase: rpc.BackupPhase_BACKUP_WRITE, Dir: dir})
	if err != nil {
		abort()
		return nil, err
	}
	out := make([]NodeBackup, len(members))
	for i, id := range members {
		report := reports[i]
		out[i] = NodeBackup{Node: string(id), Dir: report.GetDir(), StoreBytes: report.GetStoreBytes(), ChunkBytes: report.GetChunkBytes(), ChunkFiles: report.GetChunkFiles()}
	}
	return out, nil
}

func newBackupCut() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate a cluster backup id: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

func (r *Runtime) backupStepAll(ctx context.Context, members []NodeID, step *rpc.BackupStep) ([]*rpc.BackupReport, error) {
	reports := make([]*rpc.BackupReport, len(members))
	errs := make([]error, len(members))
	var wg sync.WaitGroup
	for i, id := range members {
		wg.Go(func() {
			if id == r.Cluster.Self() {
				reports[i], errs[i] = r.backup.Step(step)
			} else {
				errs[i] = r.withPeer(ctx, id, func(cli rpc.DRPCClusterClient) error {
					var err error
					reports[i], err = cli.ClusterBackup(ctx, step)
					return err
				})
			}
			if errs[i] != nil {
				errs[i] = fmt.Errorf("%s on %s: %w", step.GetPhase(), id, errs[i])
			}
		})
	}
	wg.Wait()
	return reports, errors.Join(errs...)
}

// sameRestoreCut reports whether a peer restored from the cluster backup cut it names may read
// this node's restored copies: nodes restored from one cluster backup hold the same state, so none
// holds newer state those copies could undo.
func (r *Runtime) sameRestoreCut(cut string) bool {
	return cut != "" && cut == r.currentRestoreCut()
}

// sentRestoreCut is the cluster backup this node names to its peers while its settings wait for a
// resync, so a peer restored from the same backup answers.
func (r *Runtime) sentRestoreCut() string {
	if r.replication.restoring.Load() {
		return r.currentRestoreCut()
	}
	return ""
}

func (r *Runtime) currentRestoreCut() string {
	if cut := r.restoreCut.Load(); cut != nil {
		return *cut
	}
	return ""
}

func readRestoreCut(db *database.PebbleDB) (string, error) {
	raw, err := db.Get([]byte(restoreCutKey))
	if errors.Is(err, pebble.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", restoreCutKey, err)
	}
	return string(raw), nil
}
