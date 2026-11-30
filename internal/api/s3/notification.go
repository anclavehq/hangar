package s3

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"strings"

	"github.com/gofiber/fiber/v2"

	"github.com/anclavehq/hangar/internal/service/auth"
	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/notify"
)

const (
	filterRulePrefix          = "prefix"
	filterRuleSuffix          = "suffix"
	notificationIDRandomSize  = 8
	invalidDestinationMsg     = "A specified destination ARN does not exist or is not well-formed. Verify the destination ARN."
	unsupportedDestinationMsg = "Only QueueConfiguration with a Hangar webhook ARN (arn:hangar:sqs::<target-id>:webhook) is supported."
	unsupportedEventMsg       = "The event is not supported for notifications"
)

type invalidNotificationError struct {
	message string
}

func (e *invalidNotificationError) Error() string {
	return e.message
}

func invalidNotification(format string, args ...any) error {
	return &invalidNotificationError{message: fmt.Sprintf(format, args...)}
}

type filterRuleXML struct {
	Name  string `xml:"Name"`
	Value string `xml:"Value"`
}

type notificationFilterXML struct {
	FilterRules []filterRuleXML `xml:"S3Key>FilterRule"`
}

type queueConfigurationXML struct {
	ID     string                 `xml:"Id,omitempty"`
	Queue  string                 `xml:"Queue"`
	Events []string               `xml:"Event"`
	Filter *notificationFilterXML `xml:"Filter,omitempty"`
}

type unsupportedDestinationXML struct {
	ID string `xml:"Id,omitempty"`
}

type NotificationConfigurationXML struct {
	XMLName                     xml.Name                    `xml:"NotificationConfiguration"`
	Xmlns                       string                      `xml:"xmlns,attr,omitempty"`
	QueueConfigurations         []queueConfigurationXML     `xml:"QueueConfiguration"`
	TopicConfigurations         []unsupportedDestinationXML `xml:"TopicConfiguration"`
	CloudFunctionConfigurations []unsupportedDestinationXML `xml:"CloudFunctionConfiguration"`
	EventBridgeConfiguration    *struct{}                   `xml:"EventBridgeConfiguration"`
}

func toNotificationXML(cfg bucket.NotificationConfiguration) NotificationConfigurationXML {
	out := NotificationConfigurationXML{Xmlns: xmlNamespace}
	for _, rule := range cfg.Rules {
		q := queueConfigurationXML{ID: rule.ID, Queue: notify.TargetARN(rule.TargetID), Events: rule.Events}

		var filters []filterRuleXML
		if rule.Prefix != "" {
			filters = append(filters, filterRuleXML{Name: filterRulePrefix, Value: rule.Prefix})
		}
		if rule.Suffix != "" {
			filters = append(filters, filterRuleXML{Name: filterRuleSuffix, Value: rule.Suffix})
		}
		if len(filters) > 0 {
			q.Filter = &notificationFilterXML{FilterRules: filters}
		}

		out.QueueConfigurations = append(out.QueueConfigurations, q)
	}
	return out
}

func fromNotificationXML(in NotificationConfigurationXML, targetExists func(string) bool) (bucket.NotificationConfiguration, error) {
	if len(in.TopicConfigurations) > 0 || len(in.CloudFunctionConfigurations) > 0 || in.EventBridgeConfiguration != nil {
		return bucket.NotificationConfiguration{}, invalidNotification(unsupportedDestinationMsg)
	}

	var cfg bucket.NotificationConfiguration
	seenIDs := map[string]bool{}
	for _, q := range in.QueueConfigurations {
		rule, err := notificationRule(q, targetExists)
		if err != nil {
			return bucket.NotificationConfiguration{}, err
		}

		if seenIDs[rule.ID] {
			return bucket.NotificationConfiguration{}, invalidNotification("Configuration Id %q is used twice", rule.ID)
		}
		seenIDs[rule.ID] = true

		cfg.Rules = append(cfg.Rules, rule)
	}
	return cfg, nil
}

func notificationRule(q queueConfigurationXML, targetExists func(string) bool) (bucket.NotificationRule, error) {
	targetID, err := notify.ParseTargetARN(strings.TrimSpace(q.Queue))
	if err != nil || !targetExists(targetID) {
		return bucket.NotificationRule{}, invalidNotification(invalidDestinationMsg)
	}

	if len(q.Events) == 0 {
		return bucket.NotificationRule{}, invalidNotification("At least one Event is required")
	}
	for _, e := range q.Events {
		if err := notify.ValidateEventPattern(e); err != nil {
			return bucket.NotificationRule{}, invalidNotification(unsupportedEventMsg)
		}
	}

	rule := bucket.NotificationRule{ID: q.ID, TargetID: targetID, Events: q.Events}
	if rule.ID == "" {
		if rule.ID, err = newNotificationID(); err != nil {
			return bucket.NotificationRule{}, err
		}
	}

	if q.Filter != nil {
		if err := applyFilterRules(&rule, q.Filter.FilterRules); err != nil {
			return bucket.NotificationRule{}, err
		}
	}
	return rule, nil
}

func applyFilterRules(rule *bucket.NotificationRule, filters []filterRuleXML) error {
	var hasPrefix, hasSuffix bool
	for _, f := range filters {
		switch strings.ToLower(f.Name) {
		case filterRulePrefix:
			if hasPrefix {
				return invalidNotification("Cannot specify more than one prefix rule in a filter.")
			}
			hasPrefix = true
			rule.Prefix = f.Value
		case filterRuleSuffix:
			if hasSuffix {
				return invalidNotification("Cannot specify more than one suffix rule in a filter.")
			}
			hasSuffix = true
			rule.Suffix = f.Value
		default:
			return invalidNotification("filter rule name must be either prefix or suffix")
		}
	}
	return nil
}

func newNotificationID() (string, error) {
	b := make([]byte, notificationIDRandomSize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate notification configuration id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

func handleGetBucketNotification(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermRead) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	cfg, err := bucket.GetNotification(name)
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return writeXML(c, fiber.StatusOK, toNotificationXML(cfg))
}

func handlePutBucketNotification(c *fiber.Ctx) error {
	name := c.Params("bucket")
	if !hasPerm(c, auth.PermWrite) || !keyAllowsBucket(c, name) {
		return writeError(c, fiber.StatusForbidden, "AccessDenied", "Access denied", "/"+name)
	}
	if _, err := bucket.GetBucket(name); err != nil {
		return writeError(c, fiber.StatusNotFound, "NoSuchBucket", err.Error(), "/"+name)
	}

	body, err := readControlBody(c)
	if err != nil {
		return controlBodyError(c, err, "/"+name)
	}

	var in NotificationConfigurationXML
	if err := xml.Unmarshal(body, &in); err != nil {
		return writeError(c, fiber.StatusBadRequest, "MalformedXML", "The XML you provided was not well-formed or did not validate against our published schema.", "/"+name)
	}

	cfg, err := fromNotificationXML(in, notify.TargetExists)
	var invalid *invalidNotificationError
	if errors.As(err, &invalid) {
		return writeError(c, fiber.StatusBadRequest, "InvalidArgument", invalid.message, "/"+name)
	}
	if err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}

	if err := bucket.PutNotification(name, cfg); err != nil {
		return writeError(c, fiber.StatusInternalServerError, "InternalError", err.Error(), "/"+name)
	}
	return sendEmptyOK(c)
}
