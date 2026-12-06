package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log"
	mathrand "math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const (
	quorumKillWriters    = 4
	quorumKillObjectSize = 300 * 1024
	quorumKillDedupEvery = 4
)

var errMetadataMissing = errors.New("metadata missing")

type quorumKillLoad struct {
	clients map[string]*s3.Client

	mu      sync.Mutex
	alive   []string
	acked   map[string][]byte
	bodies  [][]byte
	refused int64
	stop    atomic.Bool
}

func (l *quorumKillLoad) setAlive(ids ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.alive = ids
}

func (l *quorumKillLoad) pick() (string, []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()

	id := l.alive[mathrand.IntN(len(l.alive))]
	if len(l.bodies) > 0 && mathrand.IntN(quorumKillDedupEvery) == 0 {
		return id, l.bodies[mathrand.IntN(len(l.bodies))]
	}

	body := make([]byte, quorumKillObjectSize)
	_, _ = rand.Read(body)
	return id, body
}

func (l *quorumKillLoad) run(writer int) {
	for seq := 0; !l.stop.Load(); seq++ {
		id, body := l.pick()
		key := fmt.Sprintf("quorum/w%d/%d", writer, seq)

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		_, err := l.clients[id].PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key), Body: bytes.NewReader(body)})
		cancel()
		if err != nil {
			atomic.AddInt64(&l.refused, 1)
			continue
		}

		l.mu.Lock()
		l.acked[key] = body
		l.bodies = append(l.bodies, body)
		l.mu.Unlock()
	}
}

func (l *quorumKillLoad) ackedCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.acked)
}

func runScenarioQuorumKill() {
	h := newHarness("quorumkill")
	defer h.cleanup()
	seed := []string{fmt.Sprintf("127.0.0.1:%d", h.port(20))}
	h.addNode("a", h.port(0), h.port(10), h.port(20), nil)
	h.addNode("b", h.port(1), h.port(11), h.port(21), seed)
	h.addNode("c", h.port(2), h.port(12), h.port(22), seed)
	for _, id := range []string{"a", "b", "c"} {
		h.start(id)
		h.waitReady(id, 5*time.Second)
	}
	h.waitConverge("a", 3, 10*time.Second)
	h.createBucket("a", "testbucket")
	ak, sk := h.createS3Key("a")
	time.Sleep(500 * time.Millisecond)

	load := &quorumKillLoad{clients: map[string]*s3.Client{}, acked: map[string][]byte{}}
	for _, id := range []string{"a", "b", "c"} {
		load.clients[id] = h.s3Client(id, ak, sk)
	}
	load.setAlive("a", "b", "c")

	var wg sync.WaitGroup
	for w := 0; w < quorumKillWriters; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			load.run(w)
		}()
	}

	time.Sleep(3 * time.Second)
	fmt.Printf("SIGKILL b (acked=%d)\n", load.ackedCount())
	load.setAlive("a", "c")
	h.stop("b")
	time.Sleep(4 * time.Second)

	fmt.Printf("restart b (acked=%d)\n", load.ackedCount())
	h.start("b")
	h.waitReady("b", 8*time.Second)
	h.waitConverge("a", 3, 10*time.Second)
	load.setAlive("a", "b", "c")
	time.Sleep(3 * time.Second)

	fmt.Printf("SIGKILL c (acked=%d)\n", load.ackedCount())
	load.setAlive("a", "b")
	h.stop("c")
	time.Sleep(4 * time.Second)

	load.stop.Store(true)
	wg.Wait()
	fmt.Printf("writes stopped: acked=%d refused=%d\n", len(load.acked), load.refused)

	if len(load.acked) == 0 {
		h.cleanup()
		log.Fatal("QUORUM-KILL acknowledged no write")
	}

	metadataLost, dataLost := 0, 0
	for key, want := range load.acked {
		for _, id := range []string{"a", "b"} {
			err := readBack(load.clients[id], key, want)
			switch {
			case err == nil:
			case errors.Is(err, errMetadataMissing):
				metadataLost++
				fmt.Printf("lost %s via %s: %v\n", key, id, err)
			default:
				dataLost++
				fmt.Printf("lost %s via %s: %v\n", key, id, err)
			}
		}
	}
	if metadataLost+dataLost > 0 {
		h.cleanup()
		log.Fatalf("QUORUM-KILL reads of acknowledged objects failed on the survivors: %d without metadata, %d without data", metadataLost, dataLost)
	}
	fmt.Printf("QUORUM-KILL OK (%d acknowledged objects read back from a and b after killing b then c)\n", len(load.acked))
}

func readBack(cli *s3.Client, key string, want []byte) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	got, err := cli.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("testbucket"), Key: aws.String(key)})
	if err != nil {
		var missing *s3types.NoSuchKey
		if errors.As(err, &missing) {
			return fmt.Errorf("%w: %v", errMetadataMissing, err)
		}
		return err
	}
	defer got.Body.Close()

	body, err := io.ReadAll(got.Body)
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if !bytes.Equal(body, want) {
		return fmt.Errorf("body mismatch: got %d bytes, want %d", len(body), len(want))
	}
	return nil
}
