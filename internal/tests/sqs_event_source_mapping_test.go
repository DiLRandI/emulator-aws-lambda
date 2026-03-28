package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	lambdasdk "github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	sqssdk "github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

func TestSQSEventSourceMappingDeleteOnSuccess(t *testing.T) {
	h := newHarness(t, func(function string, payload []byte) fakeSAMResponse {
		return fakeSAMResponse{StatusCode: 200, Payload: []byte(`{"ok":true}`)}
	})
	lambdaClient := h.LambdaClient(t)
	sqsClient := h.SQSClient(t)
	queueURL, queueARN := createTestQueue(t, sqsClient, "lambda-success", map[string]string{"VisibilityTimeout": "5"})
	createMapping(t, lambdaClient, queueARN, "")

	if _, err := sqsClient.SendMessage(context.Background(), &sqssdk.SendMessageInput{
		QueueUrl:    aws.String(queueURL),
		MessageBody: aws.String("success"),
	}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 10*time.Second, func() bool {
		return h.sam.Count() >= 1
	})
	time.Sleep(3 * time.Second)
	if h.sam.Count() != 1 {
		t.Fatalf("expected exactly one invocation, got %d", h.sam.Count())
	}
	assertQueueEmpty(t, sqsClient, queueURL)
}

func TestSQSEventSourceMappingPartialBatchFailure(t *testing.T) {
	h := newHarness(t, func(function string, payload []byte) fakeSAMResponse {
		var event struct {
			Records []struct {
				MessageID string `json:"messageId"`
				Body      string `json:"body"`
			} `json:"Records"`
		}
		if err := json.Unmarshal(payload, &event); err != nil {
			t.Fatal(err)
		}
		failures := map[string]any{"batchItemFailures": []map[string]string{}}
		for _, record := range event.Records {
			if strings.Contains(record.Body, "fail") {
				failures["batchItemFailures"] = append(failures["batchItemFailures"].([]map[string]string), map[string]string{
					"itemIdentifier": record.MessageID,
				})
			}
		}
		raw, _ := json.Marshal(failures)
		return fakeSAMResponse{StatusCode: 200, Payload: raw}
	})
	lambdaClient := h.LambdaClient(t)
	sqsClient := h.SQSClient(t)
	queueURL, queueARN := createTestQueue(t, sqsClient, "lambda-partial", map[string]string{"VisibilityTimeout": "5"})
	createMapping(t, lambdaClient, queueARN, "")

	for _, body := range []string{"good", "fail"} {
		if _, err := sqsClient.SendMessage(context.Background(), &sqssdk.SendMessageInput{
			QueueUrl:    aws.String(queueURL),
			MessageBody: aws.String(body),
		}); err != nil {
			t.Fatal(err)
		}
	}

	waitFor(t, 10*time.Second, func() bool {
		return h.sam.Count() >= 2
	})
	if !bodyContainsRecord(h.sam.Invocation(0).Payload, "good") || !bodyContainsRecord(h.sam.Invocation(0).Payload, "fail") {
		t.Fatalf("expected first batch to contain both records")
	}
	if !bodyContainsRecord(h.sam.Invocation(1).Payload, "fail") {
		t.Fatalf("expected retry batch to contain only the failed record")
	}
}

func TestSQSEventSourceMappingVisibilityTimeoutRetryAndFailureDestination(t *testing.T) {
	h := newHarness(t, func(function string, payload []byte) fakeSAMResponse {
		return fakeSAMResponse{
			StatusCode: 200,
			Headers:    map[string]string{"X-Amz-Function-Error": "Handled"},
			Payload:    []byte(`{"errorMessage":"boom"}`),
		}
	})
	lambdaClient := h.LambdaClient(t)
	sqsClient := h.SQSClient(t)
	queueURL, queueARN := createTestQueue(t, sqsClient, "lambda-retry", map[string]string{"VisibilityTimeout": "5"})
	destinationURL, destinationARN := createTestQueue(t, sqsClient, "lambda-failures", map[string]string{})
	createMapping(t, lambdaClient, queueARN, destinationARN)

	if _, err := sqsClient.SendMessage(context.Background(), &sqssdk.SendMessageInput{
		QueueUrl:    aws.String(queueURL),
		MessageBody: aws.String("retry-me"),
	}); err != nil {
		t.Fatal(err)
	}

	waitFor(t, 12*time.Second, func() bool {
		return h.sam.Count() >= 2
	})

	waitFor(t, 10*time.Second, func() bool {
		out, err := sqsClient.ReceiveMessage(context.Background(), &sqssdk.ReceiveMessageInput{
			QueueUrl:            aws.String(destinationURL),
			MaxNumberOfMessages: 1,
			WaitTimeSeconds:     1,
		})
		if err != nil {
			return false
		}
		return len(out.Messages) >= 1
	})

	failuresResp, err := http.Get(h.lambdaBaseURL + "/_local/v1/failures")
	if err != nil {
		t.Fatal(err)
	}
	defer failuresResp.Body.Close()
	if body := readAll(failuresResp.Body); !strings.Contains(body, "retry-me") {
		t.Fatalf("expected persisted failures response to mention retry-me, got %s", body)
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	h := newHarness(t, func(function string, payload []byte) fakeSAMResponse {
		return fakeSAMResponse{StatusCode: 200, Payload: []byte(`{"ok":true}`)}
	})
	lambdaClient := h.LambdaClient(t)
	sqsClient := h.SQSClient(t)
	_, queueARN := createTestQueue(t, sqsClient, "lambda-persist", map[string]string{"VisibilityTimeout": "5"})
	mapping := createMapping(t, lambdaClient, queueARN, "")

	h.restartLambda(t)
	lambdaClient = h.LambdaClient(t)

	functionsOut, err := lambdaClient.ListFunctions(context.Background(), &lambdasdk.ListFunctionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(functionsOut.Functions) == 0 {
		t.Fatal("expected persisted functions after restart")
	}

	mappingsOut, err := lambdaClient.ListEventSourceMappings(context.Background(), &lambdasdk.ListEventSourceMappingsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(mappingsOut.EventSourceMappings) != 1 || aws.ToString(mappingsOut.EventSourceMappings[0].UUID) != aws.ToString(mapping.UUID) {
		t.Fatalf("expected persisted mapping after restart: %s", prettyJSON(mappingsOut.EventSourceMappings))
	}
}

func createTestQueue(t *testing.T, client *sqssdk.Client, name string, attributes map[string]string) (string, string) {
	t.Helper()
	out, err := client.CreateQueue(context.Background(), &sqssdk.CreateQueueInput{
		QueueName:  aws.String(name),
		Attributes: attributes,
	})
	if err != nil {
		t.Fatal(err)
	}
	attrs, err := client.GetQueueAttributes(context.Background(), &sqssdk.GetQueueAttributesInput{
		QueueUrl:       out.QueueUrl,
		AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		t.Fatal(err)
	}
	return aws.ToString(out.QueueUrl), attrs.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]
}

func createMapping(t *testing.T, client *lambdasdk.Client, queueARN, destinationARN string) *lambdasdk.CreateEventSourceMappingOutput {
	t.Helper()
	input := &lambdasdk.CreateEventSourceMappingInput{
		FunctionName:          aws.String("demo"),
		EventSourceArn:        aws.String(queueARN),
		BatchSize:             aws.Int32(2),
		FunctionResponseTypes: []lambdatypes.FunctionResponseType{lambdatypes.FunctionResponseTypeReportBatchItemFailures},
	}
	if destinationARN != "" {
		input.DestinationConfig = &lambdatypes.DestinationConfig{
			OnFailure: &lambdatypes.OnFailure{Destination: aws.String(destinationARN)},
		}
	}
	out, err := client.CreateEventSourceMapping(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertQueueEmpty(t *testing.T, client *sqssdk.Client, queueURL string) {
	t.Helper()
	out, err := client.ReceiveMessage(context.Background(), &sqssdk.ReceiveMessageInput{
		QueueUrl:            aws.String(queueURL),
		MaxNumberOfMessages: 1,
		WaitTimeSeconds:     1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 0 {
		t.Fatalf("expected queue to be empty, got %d messages", len(out.Messages))
	}
}
