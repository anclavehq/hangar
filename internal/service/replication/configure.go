package replication

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
)

var (
	ErrRulesInvalid   = errors.New("invalid replication rules")
	ErrNoActiveStream = errors.New("no enabled replication rule sends to this target")
	ErrServiceStopped = errors.New("replication is not running on this server")
)

const (
	maxRules     = 1000
	maxRuleIDLen = 255
)

func validateRules(cfg bucket.ReplicationConfiguration) error {
	if len(cfg.Rules) == 0 || len(cfg.Rules) > maxRules {
		return fmt.Errorf("%w: a configuration holds 1 to %d rules", ErrRulesInvalid, maxRules)
	}

	ids := map[string]bool{}
	for _, r := range cfg.Rules {
		if len(r.ID) > maxRuleIDLen {
			return fmt.Errorf("%w: rule id %q is longer than %d characters", ErrRulesInvalid, r.ID, maxRuleIDLen)
		}
		if r.ID != "" && ids[r.ID] {
			return fmt.Errorf("%w: rule id %q is used twice", ErrRulesInvalid, r.ID)
		}
		ids[r.ID] = true

		if r.TargetARN == "" {
			return fmt.Errorf("%w: rule %q has no destination", ErrRulesInvalid, r.ID)
		}
		if r.DeleteMarkers && len(r.Tags) > 0 {
			return fmt.Errorf("%w: rule %q replicates delete markers, which tag filters cannot select", ErrRulesInvalid, r.ID)
		}
	}
	return nil
}

func checkRuleTargets(ctx context.Context, bucketName string, cfg bucket.ReplicationConfiguration) error {
	checked := map[string]bool{}
	for _, r := range cfg.Rules {
		if !r.Enabled || checked[r.TargetARN] {
			continue
		}
		checked[r.TargetARN] = true

		target, err := bucket.RemoteTargetByARN(bucketName, r.TargetARN)
		if err != nil {
			return err
		}
		client, err := clientFor(ctx, bucketName, target, http.DefaultClient)
		if err != nil {
			return err
		}
		if err := checkTargetVersioning(ctx, client); err != nil {
			return err
		}
	}
	return nil
}

func Configure(ctx context.Context, bucketName string, cfg bucket.ReplicationConfiguration) error {
	if err := validateRules(cfg); err != nil {
		return err
	}

	info, err := bucket.GetBucket(bucketName)
	if err != nil {
		return err
	}
	if info.Versioning() != bucket.VersioningActive {
		return fmt.Errorf("%w: %s", bucket.ErrReplicationNeedsVersioning, bucketName)
	}

	if err := checkRuleTargets(ctx, bucketName, cfg); err != nil {
		return err
	}

	if s := Active(); s != nil {
		err = s.configure(bucketName, cfg)
	} else {
		err = bucket.PutReplication(bucketName, cfg)
	}
	if err != nil {
		return err
	}
	return object.SweepPendingVersionDeletes(bucketName)
}

func Unconfigure(bucketName string) error {
	if _, err := bucket.GetReplication(bucketName); err != nil {
		return err
	}

	if err := bucket.DeleteReplication(bucketName); err != nil {
		return err
	}
	if s := Active(); s != nil {
		if err := s.reconcile(bucketName); err != nil {
			return err
		}
	}
	return object.SweepPendingVersionDeletes(bucketName)
}

func BucketDeleted(bucketName string) error {
	if s := Active(); s != nil {
		if err := s.reconcile(bucketName); err != nil {
			return err
		}
	}
	return object.SweepPendingVersionDeletes(bucketName)
}

func Resync(bucketName, targetARN string) error {
	s := Active()
	if s == nil {
		return ErrServiceStopped
	}

	streams := s.streamsOf(bucketName, targetARN)
	if len(streams) == 0 {
		return fmt.Errorf("%w: %s %s", ErrNoActiveStream, bucketName, targetARN)
	}
	for _, st := range streams {
		if err := st.startResync(); err != nil {
			return fmt.Errorf("start resync of %s to %s: %w", bucketName, st.target.ARN(), err)
		}
	}
	return nil
}

func Status(bucketName string) ([]TargetStatus, error) {
	s := Active()
	if s == nil {
		return []TargetStatus{}, nil
	}
	return s.Status(bucketName)
}
