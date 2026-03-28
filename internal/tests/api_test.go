package tests

import (
	"context"
	"testing"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	lambdasdk "github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	sqssdk "github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"
)

func TestLambdaAPIWithSDK(t *testing.T) {
	h := newHarness(t, func(function string, payload []byte) fakeSAMResponse {
		return fakeSAMResponse{
			StatusCode: 200,
			Payload:    payload,
		}
	})
	lambdaClient := h.LambdaClient(t)
	sqsClient := h.SQSClient(t)

	listOut, err := lambdaClient.ListFunctions(context.Background(), &lambdasdk.ListFunctionsInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(listOut.Functions) != 1 || aws.ToString(listOut.Functions[0].FunctionName) != "demo" {
		t.Fatalf("unexpected functions: %s", prettyJSON(listOut.Functions))
	}

	cfgOut, err := lambdaClient.GetFunctionConfiguration(context.Background(), &lambdasdk.GetFunctionConfigurationInput{
		FunctionName: aws.String("demo"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(cfgOut.FunctionArn) == "" || aws.ToInt32(cfgOut.Timeout) != 3 {
		t.Fatalf("unexpected function configuration: %s", prettyJSON(cfgOut))
	}

	invokeOut, err := lambdaClient.Invoke(context.Background(), &lambdasdk.InvokeInput{
		FunctionName: aws.String("demo"),
		Payload:      []byte(`{"hello":"world"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(invokeOut.Payload) != `{"hello":"world"}` {
		t.Fatalf("unexpected invoke payload: %s", invokeOut.Payload)
	}
	if h.sam.Count() != 1 || h.sam.Invocation(0).Function != "DemoFunction" {
		t.Fatalf("expected DemoFunction invocation, got %#v", h.sam.Invocation(0))
	}

	queueOut, err := sqsClient.CreateQueue(context.Background(), &sqssdk.CreateQueueInput{
		QueueName: aws.String("lambda-api-queue"),
	})
	if err != nil {
		t.Fatal(err)
	}
	attrsOut, err := sqsClient.GetQueueAttributes(context.Background(), &sqssdk.GetQueueAttributesInput{
		QueueUrl:       queueOut.QueueUrl,
		AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		t.Fatal(err)
	}
	queueARN := attrsOut.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]

	mappingOut, err := lambdaClient.CreateEventSourceMapping(context.Background(), &lambdasdk.CreateEventSourceMappingInput{
		FunctionName:          aws.String("demo"),
		EventSourceArn:        aws.String(queueARN),
		BatchSize:             aws.Int32(2),
		FunctionResponseTypes: []lambdatypes.FunctionResponseType{lambdatypes.FunctionResponseTypeReportBatchItemFailures},
	})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(mappingOut.UUID) == "" || aws.ToString(mappingOut.FunctionArn) == "" {
		t.Fatalf("unexpected mapping output: %s", prettyJSON(mappingOut))
	}

	listMappingsOut, err := lambdaClient.ListEventSourceMappings(context.Background(), &lambdasdk.ListEventSourceMappingsInput{
		FunctionName: aws.String("demo"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(listMappingsOut.EventSourceMappings) != 1 {
		t.Fatalf("unexpected event source mappings: %s", prettyJSON(listMappingsOut.EventSourceMappings))
	}

	getMappingOut, err := lambdaClient.GetEventSourceMapping(context.Background(), &lambdasdk.GetEventSourceMappingInput{
		UUID: mappingOut.UUID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(getMappingOut.EventSourceArn) != queueARN {
		t.Fatalf("unexpected mapping get output: %s", prettyJSON(getMappingOut))
	}

	deleteOut, err := lambdaClient.DeleteEventSourceMapping(context.Background(), &lambdasdk.DeleteEventSourceMappingInput{
		UUID: mappingOut.UUID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(deleteOut.State) != "Deleting" {
		t.Fatalf("unexpected delete response: %s", prettyJSON(deleteOut))
	}
}
