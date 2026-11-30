package s3

import (
	"encoding/xml"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/anclavehq/hangar/internal/config"
	"github.com/anclavehq/hangar/internal/database"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
	"github.com/anclavehq/hangar/internal/service/notify"
)

func installTestWebhook(t *testing.T, id string) {
	t.Helper()

	outbox, err := events.Open(database.LocalStore())
	if err != nil {
		t.Fatalf("events.Open: %v", err)
	}
	svc, err := notify.New(outbox, notify.Config{Webhooks: []config.NotifyWebhook{{ID: id, Endpoint: "http://127.0.0.1:1/"}}, Concurrency: 1})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}
	notify.Install(svc)
	t.Cleanup(func() { notify.Install(nil) })
}

func TestFromNotificationXML(t *testing.T) {
	known := func(id string) bool { return id == "audit" }
	queue := func(inner string) string {
		return `<NotificationConfiguration><QueueConfiguration>` + inner + `</QueueConfiguration></NotificationConfiguration>`
	}

	tests := []struct {
		name    string
		body    string
		wantErr string
		want    []bucket.NotificationRule
	}{
		{name: "empty clears", body: `<NotificationConfiguration/>`},
		{
			name: "full rule",
			body: queue(`<Id>r1</Id><Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectCreated:*</Event><Event>s3:ObjectRemoved:Delete</Event>` +
				`<Filter><S3Key><FilterRule><Name>Prefix</Name><Value>img/</Value></FilterRule><FilterRule><Name>suffix</Name><Value>.jpg</Value></FilterRule></S3Key></Filter>`),
			want: []bucket.NotificationRule{{ID: "r1", TargetID: "audit", Events: []string{"s3:ObjectCreated:*", "s3:ObjectRemoved:Delete"}, Prefix: "img/", Suffix: ".jpg"}},
		},
		{name: "unknown target", body: queue(`<Queue>arn:hangar:sqs::nope:webhook</Queue><Event>s3:ObjectCreated:*</Event>`), wantErr: invalidDestinationMsg},
		{name: "malformed arn", body: queue(`<Queue>arn:aws:sqs:us-east-1:1:q</Queue><Event>s3:ObjectCreated:*</Event>`), wantErr: invalidDestinationMsg},
		{name: "unsupported event", body: queue(`<Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectRestore:Post</Event>`), wantErr: unsupportedEventMsg},
		{name: "no event", body: queue(`<Queue>arn:hangar:sqs::audit:webhook</Queue>`), wantErr: "At least one Event"},
		{
			name:    "duplicate prefix",
			body:    queue(`<Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectCreated:*</Event><Filter><S3Key><FilterRule><Name>prefix</Name><Value>a</Value></FilterRule><FilterRule><Name>prefix</Name><Value>b</Value></FilterRule></S3Key></Filter>`),
			wantErr: "more than one prefix",
		},
		{
			name:    "unknown filter name",
			body:    queue(`<Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectCreated:*</Event><Filter><S3Key><FilterRule><Name>contains</Name><Value>a</Value></FilterRule></S3Key></Filter>`),
			wantErr: "prefix or suffix",
		},
		{
			name: "duplicate ids",
			body: `<NotificationConfiguration>` +
				`<QueueConfiguration><Id>x</Id><Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectCreated:*</Event></QueueConfiguration>` +
				`<QueueConfiguration><Id>x</Id><Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectRemoved:*</Event></QueueConfiguration>` +
				`</NotificationConfiguration>`,
			wantErr: "used twice",
		},
		{
			name:    "topic destination",
			body:    `<NotificationConfiguration><TopicConfiguration><Topic>arn:aws:sns:us-east-1:1:t</Topic><Event>s3:ObjectCreated:*</Event></TopicConfiguration></NotificationConfiguration>`,
			wantErr: "Only QueueConfiguration",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var in NotificationConfigurationXML
			if err := xml.Unmarshal([]byte(tt.body), &in); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}

			cfg, err := fromNotificationXML(in, known)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err=%v want substring %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("fromNotificationXML: %v", err)
			}
			if len(cfg.Rules) != len(tt.want) {
				t.Fatalf("rules=%+v want %+v", cfg.Rules, tt.want)
			}
			for i, rule := range cfg.Rules {
				w := tt.want[i]
				if rule.ID != w.ID || rule.TargetID != w.TargetID || rule.Prefix != w.Prefix || rule.Suffix != w.Suffix || strings.Join(rule.Events, ",") != strings.Join(w.Events, ",") {
					t.Errorf("rule %d = %+v want %+v", i, rule, w)
				}
			}
		})
	}
}

func TestBucketNotificationRoundTrip(t *testing.T) {
	s := newS3TestServer(t)
	installTestWebhook(t, "audit")
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "notif"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	put := `<NotificationConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><QueueConfiguration>` +
		`<Queue>arn:hangar:sqs::audit:webhook</Queue><Event>s3:ObjectCreated:Put</Event>` +
		`<Filter><S3Key><FilterRule><Name>suffix</Name><Value>.csv</Value></FilterRule></S3Key></Filter>` +
		`</QueueConfiguration></NotificationConfiguration>`

	resp := s.do(t, http.MethodPut, "/notif", "notification=", []byte(put))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("put status=%d body=%s", resp.StatusCode, body)
	}

	info, err := bucket.GetBucket("notif")
	if err != nil || !info.EmitEvents {
		t.Fatalf("bucket flag after put = %+v, %v; want EmitEvents", info, err)
	}

	resp = s.do(t, http.MethodGet, "/notif", "notification=", nil)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, body)
	}

	var got NotificationConfigurationXML
	if err := xml.Unmarshal(body, &got); err != nil {
		t.Fatalf("decode: %v body=%s", err, body)
	}
	if len(got.QueueConfigurations) != 1 {
		t.Fatalf("queue configurations=%d want 1: %s", len(got.QueueConfigurations), body)
	}
	q := got.QueueConfigurations[0]
	if q.ID == "" || q.Queue != "arn:hangar:sqs::audit:webhook" || len(q.Events) != 1 || q.Events[0] != "s3:ObjectCreated:Put" {
		t.Fatalf("queue configuration = %+v", q)
	}
	if q.Filter == nil || len(q.Filter.FilterRules) != 1 || q.Filter.FilterRules[0] != (filterRuleXML{Name: "suffix", Value: ".csv"}) {
		t.Fatalf("filter = %+v", q.Filter)
	}

	resp = s.do(t, http.MethodPut, "/notif", "notification=", []byte(`<NotificationConfiguration/>`))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear status=%d", resp.StatusCode)
	}
	if info, err := bucket.GetBucket("notif"); err != nil || info.EmitEvents {
		t.Fatalf("bucket flag after clear = %+v, %v; want no EmitEvents", info, err)
	}
}

func TestPutBucketNotificationRejectsUnknownTarget(t *testing.T) {
	s := newS3TestServer(t)
	installTestWebhook(t, "audit")
	if _, err := bucket.CreateBucket(&bucket.CreateBucketRequest{Name: "notif"}); err != nil {
		t.Fatalf("CreateBucket: %v", err)
	}

	put := `<NotificationConfiguration><QueueConfiguration><Queue>arn:hangar:sqs::missing:webhook</Queue><Event>s3:ObjectCreated:*</Event></QueueConfiguration></NotificationConfiguration>`
	resp := s.do(t, http.MethodPut, "/notif", "notification=", []byte(put))
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d want 400 body=%s", resp.StatusCode, body)
	}
	var e ErrorXML
	if err := xml.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if e.Code != "InvalidArgument" || e.Message != invalidDestinationMsg {
		t.Fatalf("error = %s %q", e.Code, e.Message)
	}
	if info, err := bucket.GetBucket("notif"); err != nil || info.EmitEvents {
		t.Fatalf("rejected configuration flagged the bucket: %+v, %v", info, err)
	}
}
