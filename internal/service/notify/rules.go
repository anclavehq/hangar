package notify

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/anclavehq/hangar/internal/service/bucket"
	"github.com/anclavehq/hangar/internal/service/events"
)

var (
	ErrInvalidTargetARN = errors.New("a specified destination ARN does not exist or is not well-formed")
	ErrUnsupportedEvent = errors.New("the event is not supported for notifications")
)

const (
	arnPartition = "hangar"
	arnService   = "sqs"
	arnResource  = "webhook"
	arnFields    = 6

	wildcardSuffix = ":*"
)

var eventFamilies = []string{"s3:ObjectCreated:*", "s3:ObjectRemoved:*", "s3:LifecycleExpiration:*"}

func TargetARN(targetID string) string {
	return fmt.Sprintf("arn:%s:%s::%s:%s", arnPartition, arnService, targetID, arnResource)
}

func ParseTargetARN(arn string) (string, error) {
	parts := strings.Split(arn, ":")
	if len(parts) != arnFields || parts[0] != "arn" || parts[1] != arnPartition || parts[2] != arnService || parts[5] != arnResource || parts[4] == "" {
		return "", fmt.Errorf("%w: %q", ErrInvalidTargetARN, arn)
	}
	return parts[4], nil
}

func ValidateEventPattern(pattern string) error {
	if slices.Contains(eventFamilies, pattern) || slices.Contains(events.KnownNames, events.Name(pattern)) {
		return nil
	}
	return fmt.Errorf("%w: %q", ErrUnsupportedEvent, pattern)
}

func eventMatches(pattern string, name events.Name) bool {
	if family, ok := strings.CutSuffix(pattern, wildcardSuffix); ok {
		return strings.HasPrefix(string(name), family+":")
	}
	return pattern == string(name)
}

func ruleMatches(rule bucket.NotificationRule, rec events.Record) bool {
	if !strings.HasPrefix(rec.Key, rule.Prefix) || !strings.HasSuffix(rec.Key, rule.Suffix) {
		return false
	}
	return slices.ContainsFunc(rule.Events, func(pattern string) bool { return eventMatches(pattern, rec.Name) })
}

func matchingRules(cfg bucket.NotificationConfiguration, targetID string, rec events.Record) []bucket.NotificationRule {
	var matched []bucket.NotificationRule
	for _, rule := range cfg.Rules {
		if rule.TargetID == targetID && ruleMatches(rule, rec) {
			matched = append(matched, rule)
		}
	}
	return matched
}
