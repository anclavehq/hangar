package main

import (
	"fmt"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/anclavehq/hangar/tools/upgradetest/harness"
)

const (
	KiB = 1 << 10
	MiB = 1 << 20

	bucketPlain      = "plain"
	bucketVersioned  = "versioned"
	bucketCompliance = "lock-compliance"
	bucketGovernance = "lock-governance"
	bucketPublic     = "public"
	bucketConfigured = "configured"
	bucketSSE        = "sse"
	bucketScratch    = "scratch"

	escapingCollisionKey       = "collide(1).txt"
	escapingCollisionStoredKey = "collide%281%29.txt"
)

var specialKeys = []string{
	"sp ace/file one.txt",
	"paren(1).bin",
	"plus+sign+.bin",
	"unicodé/日本語/ファイル.txt",
	"pct%20literal.bin",
	"pct%zz.bin",
	"pct%2Fslash.bin",
	"100%.txt",
	"trailing/",
	"a/b/c/deep.txt",
	"tilde~star*.bin",
	"hash#frag.txt",
	"question?mark.txt",
	"amp&eq=.txt",
	"emoji-😀.txt",
	"brackets[0]{1}.bin",
}

var listPrefixes = []string{"", "sp ace/", "unicodé/", "unicodé/日本語/", "pct%", "double/", "double//", "a/b/", "plus+", "paren(", "trailing/"}

type dataset struct {
	env  *Env
	seed uint64
}

func (p *dataset) random(size int64) harness.Content {
	p.seed++
	return harness.Content{Seed: p.seed, Size: size}
}

func (p *dataset) text(size int64) harness.Content {
	p.seed++
	return harness.Content{Seed: p.seed, Size: size, Compressible: true}
}

func newSSECKey(seed uint64) []byte {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(seed*31 + uint64(i)*7)
	}
	return key
}

func provisionLegacy(cfg harness.ServerConfig, model *Model) error {
	admin := harness.NewAdmin(cfg.APIURL(), cfg.AdminToken)

	buckets := []struct {
		name      string
		versioned bool
	}{
		{bucketPlain, false},
		{bucketVersioned, true},
		{bucketCompliance, true},
		{bucketGovernance, true},
		{bucketPublic, false},
		{bucketConfigured, false},
		{bucketSSE, false},
		{bucketScratch, false},
	}
	for _, b := range buckets {
		if err := admin.CreateBucket(b.name); err != nil {
			return err
		}
		model.addBucket(b.name, b.versioned)

		token, err := admin.CreateToken(b.name, []string{"read", "write", "delete"})
		if err != nil {
			return err
		}
		model.Tokens = append(model.Tokens, TokenGrant{Bucket: b.name, Token: token, Permissions: []string{"read", "write", "delete"}})
	}

	for _, perms := range [][]string{{"read"}, {"write"}} {
		token, err := admin.CreateToken(bucketPlain, perms)
		if err != nil {
			return err
		}
		model.Tokens = append(model.Tokens, TokenGrant{Bucket: bucketPlain, Token: token, Permissions: perms})
	}

	keySpecs := []struct {
		perms   []string
		buckets []string
	}{
		{[]string{"read", "write", "delete", "admin"}, nil},
		{[]string{"read"}, []string{bucketPlain}},
		{[]string{"read", "write"}, []string{bucketScratch}},
	}
	for _, ks := range keySpecs {
		key, err := admin.CreateS3Key(ks.perms, ks.buckets)
		if err != nil {
			return err
		}
		model.S3Keys = append(model.S3Keys, key)
	}

	if err := admin.Do(http.MethodPut, "/admin/buckets/"+bucketPublic+"/public", map[string]any{"public": true}, nil); err != nil {
		return err
	}
	return admin.Do(http.MethodPut, "/admin/buckets/"+bucketConfigured+"/quota", map[string]any{"max_bytes": 10 << 30, "max_objects": 100000}, nil)
}

func configureLegacyBuckets(env *Env) error {
	ctx := env.ctx
	cli := env.s3

	for _, name := range []string{bucketVersioned, bucketCompliance, bucketGovernance} {
		if _, err := cli.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
			Bucket:                  aws.String(name),
			VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
		}); err != nil {
			return fmt.Errorf("enable versioning on %s: %w", name, err)
		}
	}

	if _, err := cli.PutObjectLockConfiguration(ctx, &s3.PutObjectLockConfigurationInput{
		Bucket:                  aws.String(bucketCompliance),
		ObjectLockConfiguration: &types.ObjectLockConfiguration{ObjectLockEnabled: types.ObjectLockEnabledEnabled},
	}); err != nil {
		return fmt.Errorf("object lock on %s: %w", bucketCompliance, err)
	}

	if _, err := cli.PutObjectLockConfiguration(ctx, &s3.PutObjectLockConfigurationInput{
		Bucket: aws.String(bucketGovernance),
		ObjectLockConfiguration: &types.ObjectLockConfiguration{
			ObjectLockEnabled: types.ObjectLockEnabledEnabled,
			Rule: &types.ObjectLockRule{DefaultRetention: &types.DefaultRetention{
				Mode: types.ObjectLockRetentionModeGovernance,
				Days: aws.Int32(1),
			}},
		},
	}); err != nil {
		return fmt.Errorf("object lock on %s: %w", bucketGovernance, err)
	}

	steps := []struct {
		name string
		run  func() error
	}{
		{"lifecycle", func() error {
			_, err := cli.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
				Bucket: aws.String(bucketConfigured),
				LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{
					ID:         aws.String("expire-tmp"),
					Status:     types.ExpirationStatusEnabled,
					Filter:     &types.LifecycleRuleFilter{Prefix: aws.String("tmp/")},
					Expiration: &types.LifecycleExpiration{Days: aws.Int32(30)},
				}}},
			})
			return err
		}},
		{"cors", func() error {
			_, err := cli.PutBucketCors(ctx, &s3.PutBucketCorsInput{
				Bucket: aws.String(bucketConfigured),
				CORSConfiguration: &types.CORSConfiguration{CORSRules: []types.CORSRule{{
					AllowedMethods: []string{"GET", "PUT"},
					AllowedOrigins: []string{"https://example.test"},
					AllowedHeaders: []string{"*"},
					ExposeHeaders:  []string{"ETag"},
					MaxAgeSeconds:  aws.Int32(600),
				}}},
			})
			return err
		}},
		{"tagging", func() error {
			_, err := cli.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
				Bucket:  aws.String(bucketConfigured),
				Tagging: &types.Tagging{TagSet: []types.Tag{{Key: aws.String("cost-center"), Value: aws.String("42")}, {Key: aws.String("env"), Value: aws.String("upgrade")}}},
			})
			return err
		}},
		{"website", func() error {
			_, err := cli.PutBucketWebsite(ctx, &s3.PutBucketWebsiteInput{
				Bucket: aws.String(bucketConfigured),
				WebsiteConfiguration: &types.WebsiteConfiguration{
					IndexDocument: &types.IndexDocument{Suffix: aws.String("index.html")},
					ErrorDocument: &types.ErrorDocument{Key: aws.String("error.html")},
				},
			})
			return err
		}},
		{"encryption", func() error {
			_, err := cli.PutBucketEncryption(ctx, &s3.PutBucketEncryptionInput{
				Bucket: aws.String(bucketConfigured),
				ServerSideEncryptionConfiguration: &types.ServerSideEncryptionConfiguration{Rules: []types.ServerSideEncryptionRule{{
					ApplyServerSideEncryptionByDefault: &types.ServerSideEncryptionByDefault{SSEAlgorithm: types.ServerSideEncryptionAes256},
				}}},
			})
			return err
		}},
	}
	for _, step := range steps {
		if err := step.run(); err != nil {
			return fmt.Errorf("configure %s on %s: %w", step.name, bucketConfigured, err)
		}
	}
	return nil
}

type putOp struct {
	bucket string
	key    string
	spec   ObjectSpec
}

func (p *dataset) runPuts(ops []putOp) error {
	for _, op := range ops {
		if _, err := p.env.put(op.bucket, op.key, op.spec); err != nil {
			return err
		}
	}
	return nil
}

func (p *dataset) seedCompressedPhase() error {
	env := p.env

	oneMiB := p.random(MiB)
	fiveMiB1 := p.random(5*MiB + 1)
	text2MiB := p.text(2 * MiB)

	ops := []putOp{
		{bucketPlain, "sizes/empty", ObjectSpec{Content: p.random(0)}},
		{bucketPlain, "sizes/one", ObjectSpec{Content: p.random(1)}},
		{bucketPlain, "sizes/4k", ObjectSpec{Content: p.random(4 * KiB)}},
		{bucketPlain, "sizes/100k", ObjectSpec{Content: p.random(100 * KiB)}},
		{bucketPlain, "sizes/1m", ObjectSpec{Content: oneMiB}},
		{bucketPlain, "sizes/5m1", ObjectSpec{Content: fiveMiB1}},
		{bucketPlain, "sizes/20m-multipart", ObjectSpec{Content: p.random(20 * MiB), PartSizes: []int64{5 * MiB, 7*MiB + 3, 5 * MiB, 3*MiB - 3}}},
		{bucketPlain, "text/4k.txt", ObjectSpec{Content: p.text(4 * KiB), ContentType: "text/plain"}},
		{bucketPlain, "text/2m.txt", ObjectSpec{Content: text2MiB, ContentType: "text/plain"}},
		{bucketPlain, "text/9m.txt", ObjectSpec{Content: p.text(9 * MiB), ContentType: "text/plain"}},
		{bucketPlain, "dedup/a-1m", ObjectSpec{Content: oneMiB}},
		{bucketPlain, "dedup/b-1m", ObjectSpec{Content: oneMiB}},
		{bucketPlain, "dedup/c-5m1", ObjectSpec{Content: fiveMiB1}},
		{bucketPlain, "dedup/text-2m", ObjectSpec{Content: text2MiB}},
		{bucketPlain, "meta/rich.bin", ObjectSpec{
			Content:      p.random(10 * KiB),
			ContentType:  "application/x-hangar",
			CacheControl: "max-age=60",
			Metadata:     map[string]string{"owner": "ops", "purpose": "upgrade-test"},
			Tags:         map[string]string{"env": "test", "team": "storage"},
		}},
		{bucketPlain, "meta/tagged-multipart.bin", ObjectSpec{
			Content:     p.random(11 * MiB),
			PartSizes:   []int64{5 * MiB, 6 * MiB},
			ContentType: "application/octet-stream",
			Metadata:    map[string]string{"kind": "multipart"},
			Tags:        map[string]string{"stage": "legacy"},
		}},
		{bucketPlain, "http/small.bin", ObjectSpec{Content: p.random(3000), ViaHTTPAPI: true}},
		{bucketPlain, "http/medium.bin", ObjectSpec{Content: p.random(200 * KiB), ViaHTTPAPI: true}},
		{bucketPlain, "http/big.bin", ObjectSpec{Content: p.random(6 * MiB), ViaHTTPAPI: true}},
		{bucketPlain, "http/with space.bin", ObjectSpec{Content: p.random(1000), ViaHTTPAPI: true}},
		{bucketPlain, "mutate/overwrite-me.bin", ObjectSpec{Content: p.random(50 * KiB)}},
		{bucketPlain, "mutate/overwrite-me.bin", ObjectSpec{Content: p.random(2 * MiB)}},
		{bucketPlain, "mutate/delete-me.bin", ObjectSpec{Content: p.random(300 * KiB)}},
		{bucketPlain, "mutate/deleted-in-legacy.bin", ObjectSpec{Content: p.random(70 * KiB)}},
		{bucketPublic, "index.html", ObjectSpec{Content: p.text(KiB), ContentType: "text/html"}},
		{bucketPublic, "assets/logo.bin", ObjectSpec{Content: p.random(50 * KiB)}},
		{bucketConfigured, "cfg/auto-encrypted.bin", ObjectSpec{Content: p.random(500 * KiB)}},
		{bucketConfigured, "cfg/plain.txt", ObjectSpec{Content: p.text(20 * KiB)}},
	}
	for i, key := range specialKeys {
		ops = append(ops, putOp{bucketPlain, key, ObjectSpec{Content: p.random(int64(1000 + i*517))}})
	}
	if err := p.runPuts(ops); err != nil {
		return err
	}

	if err := env.delete(bucketPlain, "mutate/deleted-in-legacy.bin"); err != nil {
		return err
	}
	if err := p.seedEscapingCollision(); err != nil {
		return err
	}

	if err := p.seedVersioned(); err != nil {
		return err
	}
	if err := p.seedLocked(); err != nil {
		return err
	}
	if err := p.seedSSE(); err != nil {
		return err
	}

	if err := env.startPending(bucketPlain, "pending/three-parts.bin", ObjectSpec{
		Content:   p.random(12 * MiB),
		PartSizes: []int64{5 * MiB, 5 * MiB, 2 * MiB},
	}, 2); err != nil {
		return err
	}
	return env.startPending(bucketPlain, "pending/sp ace(1)+é.bin", ObjectSpec{
		Content:   p.random(6 * MiB),
		PartSizes: []int64{5 * MiB, MiB},
		Metadata:  map[string]string{"pending": "yes"},
	}, 1)
}

func (p *dataset) seedEscapingCollision() error {
	raw, err := p.env.put(bucketPlain, escapingCollisionKey, ObjectSpec{Content: p.random(3 * KiB), ViaHTTPAPI: true, RawHTTPPath: true})
	if err != nil {
		return err
	}
	escaped, err := p.env.put(bucketPlain, escapingCollisionKey, ObjectSpec{Content: p.random(4 * KiB)})
	if err != nil {
		return err
	}

	plain := p.env.model.bucket(bucketPlain)
	plain.Keys[escapingCollisionKey] = []Version{{Object: raw}}
	plain.Keys[escapingCollisionStoredKey] = []Version{{Object: escaped}}
	return nil
}

func (p *dataset) seedVersioned() error {
	env := p.env
	ops := []putOp{
		{bucketVersioned, "doc.txt", ObjectSpec{Content: p.text(4 * KiB)}},
		{bucketVersioned, "doc.txt", ObjectSpec{Content: p.random(200 * KiB)}},
		{bucketVersioned, "gone.txt", ObjectSpec{Content: p.random(10 * KiB)}},
		{bucketVersioned, "gone.txt", ObjectSpec{Content: p.random(5 * MiB)}},
		{bucketVersioned, "spec ial/ver+sion(1).txt", ObjectSpec{Content: p.random(2 * KiB)}},
		{bucketVersioned, "spec ial/ver+sion(1).txt", ObjectSpec{Content: p.random(3 * KiB)}},
		{bucketVersioned, "pruned.txt", ObjectSpec{Content: p.random(1500 * KiB)}},
		{bucketVersioned, "pruned.txt", ObjectSpec{Content: p.random(1600 * KiB)}},
		{bucketVersioned, "pruned.txt", ObjectSpec{Content: p.random(1700 * KiB)}},
	}
	if err := p.runPuts(ops); err != nil {
		return err
	}

	if err := env.delete(bucketVersioned, "doc.txt"); err != nil {
		return err
	}
	if _, err := env.put(bucketVersioned, "doc.txt", ObjectSpec{Content: p.random(MiB)}); err != nil {
		return err
	}
	if err := env.delete(bucketVersioned, "gone.txt"); err != nil {
		return err
	}

	middle := env.model.bucket(bucketVersioned).Keys["pruned.txt"][1].ID
	return env.deleteVersion(bucketVersioned, "pruned.txt", middle)
}

func (p *dataset) seedLocked() error {
	until := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	ops := []putOp{
		{bucketCompliance, "c/report.bin", ObjectSpec{Content: p.random(50 * KiB), Lock: &LockSpec{Mode: "COMPLIANCE", RetainUntil: until}}},
		{bucketCompliance, "c/report.bin", ObjectSpec{Content: p.random(6 * MiB), Lock: &LockSpec{Mode: "COMPLIANCE", RetainUntil: until}}},
		{bucketGovernance, "g/ledger.csv", ObjectSpec{Content: p.text(300 * KiB), Lock: &LockSpec{Mode: "GOVERNANCE", RetainUntil: until}}},
		{bucketGovernance, "g/hold.bin", ObjectSpec{Content: p.random(10 * KiB), Lock: &LockSpec{LegalHold: true}}},
		{bucketGovernance, "g/default-retention.bin", ObjectSpec{Content: p.random(20 * KiB)}},
	}
	return p.runPuts(ops)
}

func (p *dataset) seedSSE() error {
	key := func() []byte { p.seed++; return newSSECKey(p.seed) }

	ops := []putOp{
		{bucketSSE, "sse-s3/small.bin", ObjectSpec{Content: p.random(2 * KiB), SSE: sseS3}},
		{bucketSSE, "sse-s3/big.bin", ObjectSpec{Content: p.random(6 * MiB), SSE: sseS3}},
		{bucketSSE, "sse-s3/multipart.bin", ObjectSpec{Content: p.random(6 * MiB), PartSizes: []int64{5 * MiB, MiB}, SSE: sseS3}},
		{bucketSSE, "sse-c/small.bin", ObjectSpec{Content: p.random(3 * KiB), SSE: sseCustomer, SSECKey: key()}},
		{bucketSSE, "sse-c/big.bin", ObjectSpec{Content: p.random(9 * MiB), SSE: sseCustomer, SSECKey: key()}},
		{bucketSSE, "sse-c/multipart.bin", ObjectSpec{Content: p.random(10*MiB + 100*KiB), PartSizes: []int64{5 * MiB, 5 * MiB, 100 * KiB}, SSE: sseCustomer, SSECKey: key()}},
	}
	if err := p.runPuts(ops); err != nil {
		return err
	}

	if err := p.env.startPending(bucketSSE, "pending/sse-s3-multipart.bin", ObjectSpec{
		Content: p.random(11 * MiB), PartSizes: []int64{5 * MiB, 5 * MiB, MiB}, SSE: sseS3,
	}, 1); err != nil {
		return err
	}
	return p.env.startPending(bucketSSE, "pending/sse-c-multipart.bin", ObjectSpec{
		Content: p.random(7 * MiB), PartSizes: []int64{5 * MiB, 2 * MiB}, SSE: sseCustomer, SSECKey: key(),
	}, 1)
}

func (p *dataset) seedUncompressedPhase() error {
	plain := p.env.model.bucket(bucketPlain)
	text2MiB := plain.current("text/2m.txt").Spec.Content
	oneMiB := plain.current("sizes/1m").Spec.Content

	ops := []putOp{
		{bucketPlain, "phase2/dup-of-text-2m.txt", ObjectSpec{Content: text2MiB}},
		{bucketPlain, "phase2/dup-of-1m.bin", ObjectSpec{Content: oneMiB}},
		{bucketPlain, "phase2/raw-3m.bin", ObjectSpec{Content: p.random(3 * MiB)}},
		{bucketPlain, "phase2/text-6m.txt", ObjectSpec{Content: p.text(6 * MiB)}},
		{bucketPlain, "phase2/sp ace+(x).txt", ObjectSpec{Content: p.text(9 * KiB)}},
		{bucketVersioned, "doc.txt", ObjectSpec{Content: p.text(500 * KiB)}},
		{bucketSSE, "sse-c/phase2.bin", ObjectSpec{Content: p.random(2 * MiB), SSE: sseCustomer, SSECKey: newSSECKey(p.seed + 1000)}},
	}
	return p.runPuts(ops)
}
