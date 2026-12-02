package iam

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/idleticker"
)

const sweepInterval = time.Minute

// sessionSweeper deletes expired sessions. Its ticker runs only while sessions exist, so a server
// that issues none does no periodic work.
type sessionSweeper struct {
	ticker *idleticker.Ticker
	exist  atomic.Bool
}

var sweeper = &sessionSweeper{ticker: idleticker.New(sweepInterval)}

func (s *sessionSweeper) sessionsExist() {
	s.exist.Store(true)
	s.ticker.Notify()
}

// RunSessionSweeper sweeps until the context is done.
func RunSessionSweeper(ctx context.Context) {
	sweeper.run(ctx)
}

func (s *sessionSweeper) run(ctx context.Context) {
	defer s.ticker.Stop()

	s.exist.Store(anySession())
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.ticker.Woken():
		case <-s.ticker.C(s.exist.Load()):
			s.sweep()
		}
	}
}

func (s *sessionSweeper) sweep() {
	db, err := store()
	if err != nil {
		return
	}

	remaining, err := sweepExpiredSessions(db, time.Now())
	if err != nil {
		log.Warn().Err(err).Msg("iam: failed to sweep expired sessions")
		return
	}
	s.exist.Store(remaining > 0)
}

func anySession() bool {
	db, err := store()
	if err != nil {
		return false
	}

	iter, err := db.NewIteratorWithPrefix([]byte(sessionPrefix))
	if err != nil {
		return false
	}
	defer iter.Close()
	return iter.First()
}

// sweepExpiredSessions deletes the sessions expired at now and returns how many remain.
func sweepExpiredSessions(db *database.PebbleDB, now time.Time) (int, error) {
	sessions, err := listRecords[Session](db, sessionPrefix)
	if err != nil {
		return 0, err
	}

	var deletions []database.BatchOp
	for _, session := range sessions {
		if now.UnixMilli() >= session.ExpiresAt {
			deletions = append(deletions, database.BatchOp{Key: sessionKey(session.AccessKeyID), Delete: true})
		}
	}

	if len(deletions) > 0 {
		if err := db.ApplyBatch(deletions); err != nil {
			return 0, fmt.Errorf("delete %d expired sessions: %w", len(deletions), err)
		}
	}
	return len(sessions) - len(deletions), nil
}
