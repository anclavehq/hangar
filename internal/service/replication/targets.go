package replication

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/phuslu/log"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/object"
)

var (
	ErrTargetInvalid      = errors.New("invalid remote target")
	ErrTargetNotVersioned = errors.New("the target bucket must have versioning enabled")
	ErrTargetUnreachable  = errors.New("the target bucket could not be reached with these credentials")
)

const (
	targetCheckTimeout     = 15 * time.Second
	targetIDBytes          = 8
	versioningEnabledState = "Enabled"
)

type TargetInput struct {
	Endpoint     string `json:"endpoint"`
	TargetBucket string `json:"target_bucket"`
	Region       string `json:"region,omitempty"`
	AccessKeyID  string `json:"access_key_id"`
	SecretKey    string `json:"secret_key"`
}

type TargetView struct {
	ID           string `json:"id"`
	ARN          string `json:"arn"`
	Endpoint     string `json:"endpoint"`
	TargetBucket string `json:"target_bucket"`
	Region       string `json:"region"`
	AccessKeyID  string `json:"access_key_id"`
	CreatedAt    int64  `json:"created_at"`

	Warnings []string `json:"warnings,omitempty"`
}

func viewOf(t bucket.RemoteTarget) TargetView {
	return TargetView{
		ID:           t.ID,
		ARN:          t.ARN(),
		Endpoint:     t.Endpoint,
		TargetBucket: t.TargetBucket,
		Region:       t.Region,
		AccessKeyID:  t.AccessKeyID,
		CreatedAt:    t.CreatedAt,
	}
}

func (in TargetInput) validate() error {
	if _, err := parseEndpoint(in.Endpoint); err != nil {
		return fmt.Errorf("%w: %w", ErrTargetInvalid, err)
	}
	if err := bucket.BucketName(in.TargetBucket); err != nil {
		return fmt.Errorf("%w: target bucket: %w", ErrTargetInvalid, err)
	}
	if strings.TrimSpace(in.AccessKeyID) == "" || in.SecretKey == "" {
		return fmt.Errorf("%w: access key id and secret key are required", ErrTargetInvalid)
	}
	return nil
}

func AddTarget(ctx context.Context, bucketName string, in TargetInput) (TargetView, error) {
	if err := in.validate(); err != nil {
		return TargetView{}, err
	}
	if in.Region == "" {
		in.Region = defaultRegion
	}

	id, err := newTargetID()
	if err != nil {
		return TargetView{}, err
	}

	sealed, err := sealSecret(ctx, bucketName, id, in.SecretKey)
	if err != nil {
		return TargetView{}, err
	}

	target := bucket.RemoteTarget{
		ID:           id,
		Endpoint:     in.Endpoint,
		TargetBucket: in.TargetBucket,
		Region:       in.Region,
		AccessKeyID:  in.AccessKeyID,
		CreatedAt:    time.Now().UnixMilli(),
	}
	sealed.applyTo(&target)

	client, err := newS3Client(target, in.SecretKey, http.DefaultClient)
	if err != nil {
		return TargetView{}, err
	}
	if err := checkTargetVersioning(ctx, client); err != nil {
		return TargetView{}, err
	}

	if err := bucket.AddRemoteTarget(bucketName, target); err != nil {
		return TargetView{}, err
	}

	view := viewOf(target)
	if err := checkTargetProbe(ctx, client); err != nil {
		warning := fmt.Sprintf("HEAD on target bucket %s failed (%v): a change the target keeps failing is retried until another change goes through or the heal pass runs", client.bucket, err)
		log.Warn().Err(err).Str("bucket", bucketName).Str("target", target.ARN()).Msg("replication target refuses HEAD on its bucket, the liveness probe will fail")
		view.Warnings = append(view.Warnings, warning)
	}
	return view, nil
}

func ListTargets(bucketName string) ([]TargetView, error) {
	if _, err := bucket.GetBucket(bucketName); err != nil {
		return nil, err
	}

	targets, err := bucket.ListRemoteTargets(bucketName)
	if err != nil {
		return nil, err
	}

	out := make([]TargetView, 0, len(targets))
	for _, t := range targets {
		out = append(out, viewOf(t))
	}
	return out, nil
}

func RemoveTarget(bucketName, id string) error {
	if err := bucket.RemoveRemoteTarget(bucketName, id); err != nil {
		return err
	}
	return object.SweepPendingVersionDeletes(bucketName)
}

func clientFor(ctx context.Context, bucketName string, target bucket.RemoteTarget, httpClient *http.Client) (*s3Client, error) {
	secret, err := resolveSecret(ctx, bucketName, target)
	if err != nil {
		return nil, err
	}
	return newS3Client(target, secret, httpClient)
}

func newS3Client(target bucket.RemoteTarget, secret string, httpClient *http.Client) (*s3Client, error) {
	endpoint, err := parseEndpoint(target.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("target %s: %w", target.ID, err)
	}

	return &s3Client{
		endpoint:  endpoint,
		bucket:    target.TargetBucket,
		region:    target.Region,
		accessKey: target.AccessKeyID,
		secretKey: secret,
		http:      httpClient,
		now:       time.Now,
	}, nil
}

func checkTargetVersioning(ctx context.Context, client *s3Client) error {
	ctx, cancel := context.WithTimeout(ctx, targetCheckTimeout)
	defer cancel()

	status, err := client.bucketVersioning(ctx)
	if err != nil {
		return fmt.Errorf("%w: %s: %w", ErrTargetUnreachable, client.bucket, err)
	}
	if status != versioningEnabledState {
		return fmt.Errorf("%w: %s", ErrTargetNotVersioned, client.bucket)
	}
	return nil
}

func checkTargetProbe(ctx context.Context, client *s3Client) error {
	ctx, cancel := context.WithTimeout(ctx, targetCheckTimeout)
	defer cancel()
	return client.headBucket(ctx)
}

func newTargetID() (string, error) {
	buf := make([]byte, targetIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate target id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}
