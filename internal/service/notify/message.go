package notify

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/anclavehq/hangar/internal/service/events"
)

const (
	eventVersion    = "2.1"
	eventSource     = "aws:s3"
	s3SchemaVersion = "1.0"
	eventTimeLayout = "2006-01-02T15:04:05.000Z"
	eventNamePrefix = "s3:"
)

type eventMessage struct {
	Records []eventRecord `json:"Records"`
}

type eventRecord struct {
	EventVersion      string             `json:"eventVersion"`
	EventSource       string             `json:"eventSource"`
	AWSRegion         string             `json:"awsRegion"`
	EventTime         string             `json:"eventTime"`
	EventName         string             `json:"eventName"`
	UserIdentity      identity           `json:"userIdentity"`
	RequestParameters *requestParameters `json:"requestParameters,omitempty"`
	ResponseElements  map[string]string  `json:"responseElements,omitempty"`
	S3                s3Entity           `json:"s3"`
}

type identity struct {
	PrincipalID string `json:"principalId"`
}

type requestParameters struct {
	SourceIPAddress string `json:"sourceIPAddress"`
}

type s3Entity struct {
	SchemaVersion   string   `json:"s3SchemaVersion"`
	ConfigurationID string   `json:"configurationId"`
	Bucket          s3Bucket `json:"bucket"`
	Object          s3Object `json:"object"`
}

type s3Bucket struct {
	Name          string   `json:"name"`
	OwnerIdentity identity `json:"ownerIdentity"`
	ARN           string   `json:"arn"`
}

type s3Object struct {
	Key       string `json:"key"`
	Size      *int64 `json:"size,omitempty"`
	ETag      string `json:"eTag,omitempty"`
	VersionID string `json:"versionId,omitempty"`
	Sequencer string `json:"sequencer"`
}

func newEventMessage(rec events.Record, configurationID, region string) eventMessage {
	out := eventRecord{
		EventVersion: eventVersion,
		EventSource:  eventSource,
		AWSRegion:    region,
		EventTime:    time.UnixMilli(rec.TimeMilli).UTC().Format(eventTimeLayout),
		EventName:    strings.TrimPrefix(string(rec.Name), eventNamePrefix),
		UserIdentity: identity{PrincipalID: rec.Principal},
		S3: s3Entity{
			SchemaVersion:   s3SchemaVersion,
			ConfigurationID: configurationID,
			Bucket: s3Bucket{
				Name: rec.Bucket,
				ARN:  "arn:aws:s3:::" + rec.Bucket,
			},
			Object: s3Object{
				Key:       encodeEventKey(rec.Key),
				ETag:      rec.ETag,
				VersionID: rec.VersionID,
				Sequencer: fmt.Sprintf("%016X", rec.Sequence),
			},
		},
	}

	if rec.Name.IsCreation() {
		size := rec.Size
		out.S3.Object.Size = &size
	}
	if rec.SourceIP != "" {
		out.RequestParameters = &requestParameters{SourceIPAddress: rec.SourceIP}
	}
	if rec.RequestID != "" {
		out.ResponseElements = map[string]string{"x-amz-request-id": rec.RequestID, "x-amz-id-2": rec.RequestID}
	}

	return eventMessage{Records: []eventRecord{out}}
}

func encodeEventKey(key string) string {
	return strings.ReplaceAll(url.QueryEscape(key), "%2F", "/")
}
