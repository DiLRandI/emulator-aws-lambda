package sqs

import (
	"testing"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

func TestParsePartialBatchFailures(t *testing.T) {
	failed, err := parsePartialBatchFailures([]byte(`{"batchItemFailures":[{"itemIdentifier":"one"}]}`), []string{"ReportBatchItemFailures"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := failed["one"]; !ok {
		t.Fatal("expected one to be marked as failed")
	}
}

func TestValidateFailedMessageIDs(t *testing.T) {
	err := validateFailedMessageIDs([]sqstypes.Message{
		{MessageId: aws.String("known")},
	}, map[string]struct{}{"unknown": {}})
	if err == nil {
		t.Fatal("expected unknown itemIdentifier to be rejected")
	}
}
