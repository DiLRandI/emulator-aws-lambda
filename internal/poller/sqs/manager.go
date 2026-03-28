package sqs

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand"
	"sync"
	"time"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	sqssdk "github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	"emulator-aws-lambda/internal/config"
	"emulator-aws-lambda/internal/httpx"
	"emulator-aws-lambda/internal/model"
	"emulator-aws-lambda/internal/service/functions"
	"emulator-aws-lambda/internal/service/invoke"
	"emulator-aws-lambda/internal/storage"
)

type Manager struct {
	cfg       config.Config
	store     storage.Store
	functions *functions.Service
	invoke    *invoke.Service
	logger    *slog.Logger
	ownerID   string
	sqs       *sqssdk.Client

	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	workers map[string]context.CancelFunc
}

func NewManager(cfg config.Config, store storage.Store, functions *functions.Service, invoke *invoke.Service, logger *slog.Logger) (*Manager, error) {
	awsCfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(cfg.Region),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.DefaultAccessKeyID, cfg.DefaultSecretAccessKey, cfg.DefaultSessionToken)),
	)
	if err != nil {
		return nil, err
	}
	awsCfg.BaseEndpoint = aws.String(cfg.SQSEndpoint)
	return &Manager{
		cfg:       cfg,
		store:     store,
		functions: functions,
		invoke:    invoke,
		logger:    logger,
		ownerID:   httpx.NewRequestID(),
		sqs:       sqssdk.NewFromConfig(awsCfg),
		workers:   map[string]context.CancelFunc{},
	}, nil
}

func (m *Manager) Start(ctx context.Context) error {
	m.ctx, m.cancel = context.WithCancel(ctx)
	mappings, err := m.store.ListEnabledEventSourceMappings(ctx)
	if err != nil {
		return err
	}
	for _, mapping := range mappings {
		m.UpsertMapping(mapping)
	}
	return nil
}

func (m *Manager) Close() {
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for uuid, cancel := range m.workers {
		cancel()
		delete(m.workers, uuid)
	}
}

func (m *Manager) UpsertMapping(mapping model.EventSourceMapping) {
	if !mapping.Enabled {
		m.RemoveMapping(mapping.UUID)
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.workers[mapping.UUID]; ok {
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	m.workers[mapping.UUID] = cancel
	go func() {
		defer func() {
			m.mu.Lock()
			delete(m.workers, mapping.UUID)
			m.mu.Unlock()
		}()
		m.runWorker(ctx, mapping)
	}()
}

func (m *Manager) RemoveMapping(uuid string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cancel, ok := m.workers[uuid]
	if !ok {
		return
	}
	cancel()
	delete(m.workers, uuid)
}

func (m *Manager) runWorker(ctx context.Context, mapping model.EventSourceMapping) {
	jitter := time.Duration(rand.Int63n(int64(maxDuration(m.cfg.PollerWorkerJitter, 1*time.Millisecond))))
	select {
	case <-ctx.Done():
		return
	case <-time.After(jitter):
	}

	acquired, err := m.store.AcquirePollerLease(ctx, mapping.UUID, m.ownerID, m.cfg.PollerLeaseDuration, time.Now().UTC())
	if err != nil || !acquired {
		m.log("failed to acquire poller lease", "mapping_uuid", mapping.UUID, "error", err)
		return
	}
	defer func() {
		_ = m.store.ReleasePollerLease(context.Background(), mapping.UUID, m.ownerID)
	}()

	renewCtx, renewCancel := context.WithCancel(ctx)
	defer renewCancel()
	go m.renewLeaseLoop(renewCtx, mapping.UUID)

	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		batch, err := m.collectBatch(ctx, mapping)
		if err != nil {
			m.log("failed to collect SQS batch", "mapping_uuid", mapping.UUID, "error", err)
			_ = m.store.UpdateEventSourceMappingState(context.Background(), mapping.UUID, "Enabled", "POLLING", "ReceiveError", time.Now().UTC())
			time.Sleep(m.cfg.PollerIdleSleep)
			continue
		}
		if len(batch) == 0 {
			time.Sleep(m.cfg.PollerIdleSleep)
			continue
		}

		function, _, err := m.functions.Resolve(ctx, mapping.FunctionName)
		if err != nil {
			m.log("failed to resolve function for mapping", "mapping_uuid", mapping.UUID, "error", err)
			m.handleFailedRecords(ctx, mapping, batch, "ResolveFunctionError", err.Error())
			continue
		}

		payload, err := buildSQSEventPayload(m.cfg.Region, mapping.EventSourceArn, batch)
		if err != nil {
			m.log("failed to encode SQS event payload", "mapping_uuid", mapping.UUID, "error", err)
			m.handleFailedRecords(ctx, mapping, batch, "EncodeEventError", err.Error())
			continue
		}

		response, err := m.invoke.InvokeBatch(ctx, function, payload)
		if err != nil {
			m.log("function invocation failed", "mapping_uuid", mapping.UUID, "error", err)
			m.handleFailedRecords(ctx, mapping, batch, "InvokeError", err.Error())
			continue
		}
		if response.FunctionError != "" || response.StatusCode >= 300 {
			message := fmt.Sprintf("status=%d function_error=%s", response.StatusCode, response.FunctionError)
			m.handleFailedRecords(ctx, mapping, batch, "FunctionError", message)
			continue
		}

		failedMessageIDs, parseErr := parsePartialBatchFailures(response.Payload, mapping.FunctionResponseTypes)
		if parseErr != nil {
			m.handleFailedRecords(ctx, mapping, batch, "InvalidPartialBatchResponse", parseErr.Error())
			continue
		}
		if err := validateFailedMessageIDs(batch, failedMessageIDs); err != nil {
			m.handleFailedRecords(ctx, mapping, batch, "InvalidPartialBatchResponse", err.Error())
			continue
		}

		succeeded, failed := partitionBatch(batch, failedMessageIDs)
		if len(succeeded) > 0 {
			if err := m.deleteMessages(ctx, mapping.QueueURL, succeeded); err != nil {
				m.log("failed to delete successful SQS messages", "mapping_uuid", mapping.UUID, "error", err)
			}
		}
		if len(failed) > 0 {
			m.handleFailedRecords(ctx, mapping, failed, "PartialBatchFailure", "function reported itemIdentifier failures")
			_ = m.store.UpdateEventSourceMappingState(context.Background(), mapping.UUID, "Enabled", "POLLING", "PartiallyFailed", time.Now().UTC())
			continue
		}
		_ = m.store.UpdateEventSourceMappingState(context.Background(), mapping.UUID, "Enabled", "POLLING", "OK", time.Now().UTC())
	}
}

func (m *Manager) renewLeaseLoop(ctx context.Context, mappingUUID string) {
	ticker := time.NewTicker(m.cfg.PollerRenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ok, err := m.store.RenewPollerLease(ctx, mappingUUID, m.ownerID, m.cfg.PollerLeaseDuration, time.Now().UTC())
			if err != nil || !ok {
				m.log("failed to renew poller lease", "mapping_uuid", mappingUUID, "error", err)
				return
			}
		}
	}
}

func (m *Manager) collectBatch(ctx context.Context, mapping model.EventSourceMapping) ([]sqstypes.Message, error) {
	deadline := time.Now().Add(time.Duration(mapping.MaximumBatchingWindowInSeconds) * time.Second)
	target := mapping.BatchSize
	if target < 1 {
		target = 1
	}
	var messages []sqstypes.Message
	for int32(len(messages)) < target {
		maxReceive := int32(10)
		remaining := target - int32(len(messages))
		if remaining < maxReceive {
			maxReceive = remaining
		}
		out, err := m.sqs.ReceiveMessage(ctx, &sqssdk.ReceiveMessageInput{
			QueueUrl:              aws.String(mapping.QueueURL),
			MaxNumberOfMessages:   maxReceive,
			WaitTimeSeconds:       m.cfg.PollerReceiveWait,
			AttributeNames:        []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameAll},
			MessageAttributeNames: []string{"All"},
		})
		if err != nil {
			return nil, err
		}
		messages = append(messages, out.Messages...)
		if len(messages) == 0 || int32(len(messages)) >= target || mapping.MaximumBatchingWindowInSeconds == 0 || time.Now().After(deadline) {
			break
		}
	}
	return messages, nil
}

func (m *Manager) deleteMessages(ctx context.Context, queueURL string, messages []sqstypes.Message) error {
	if len(messages) == 1 {
		_, err := m.sqs.DeleteMessage(ctx, &sqssdk.DeleteMessageInput{
			QueueUrl:      aws.String(queueURL),
			ReceiptHandle: messages[0].ReceiptHandle,
		})
		return err
	}
	entries := make([]sqstypes.DeleteMessageBatchRequestEntry, 0, len(messages))
	for i, message := range messages {
		entries = append(entries, sqstypes.DeleteMessageBatchRequestEntry{
			Id:            aws.String(fmt.Sprintf("msg-%d", i)),
			ReceiptHandle: message.ReceiptHandle,
		})
	}
	_, err := m.sqs.DeleteMessageBatch(ctx, &sqssdk.DeleteMessageBatchInput{
		QueueUrl: aws.String(queueURL),
		Entries:  entries,
	})
	return err
}

func (m *Manager) handleFailedRecords(ctx context.Context, mapping model.EventSourceMapping, messages []sqstypes.Message, errorType, errorMessage string) {
	for _, message := range messages {
		envelope, payload := buildFailureEnvelope(mapping, message, errorType, errorMessage)
		if _, err := m.store.InsertFailureRecord(ctx, model.FailureRecord{
			MappingUUID:    mapping.UUID,
			FunctionArn:    mapping.FunctionArn,
			EventSourceArn: mapping.EventSourceArn,
			DestinationArn: mapping.DestinationOnFailureArn,
			Outcome:        "stored",
			ErrorType:      errorType,
			ErrorMessage:   errorMessage,
			RequestID:      envelope.RequestID,
			MessageID:      envelope.Record.MessageID,
			ReceiveCount:   envelope.Record.ApproximateReceiveCount,
			PayloadJSON:    payload,
			CreatedAt:      time.Now().UTC(),
		}); err != nil {
			m.log("failed to persist invocation failure", "mapping_uuid", mapping.UUID, "error", err)
		}
		if mapping.DestinationOnFailureArn == "" {
			continue
		}
		queueName, ok := model.QueueNameFromARN(mapping.DestinationOnFailureArn)
		if !ok {
			continue
		}
		getURL, err := m.sqs.GetQueueUrl(ctx, &sqssdk.GetQueueUrlInput{QueueName: aws.String(queueName)})
		if err != nil {
			m.log("failed to resolve failure destination queue", "mapping_uuid", mapping.UUID, "error", err)
			continue
		}
		if _, err := m.sqs.SendMessage(ctx, &sqssdk.SendMessageInput{
			QueueUrl:    getURL.QueueUrl,
			MessageBody: aws.String(payload),
		}); err != nil {
			m.log("failed to publish failure destination message", "mapping_uuid", mapping.UUID, "error", err)
			continue
		}
	}
	_ = m.store.UpdateEventSourceMappingState(context.Background(), mapping.UUID, "Enabled", "POLLING", "ProcessingFailed", time.Now().UTC())
}

func (m *Manager) log(msg string, args ...any) {
	if m.logger != nil {
		m.logger.Warn(msg, args...)
	}
}

type failureEnvelope struct {
	MappingUUID    string        `json:"mappingUUID"`
	FunctionArn    string        `json:"functionArn"`
	EventSourceArn string        `json:"eventSourceArn"`
	ErrorType      string        `json:"errorType"`
	ErrorMessage   string        `json:"errorMessage"`
	RequestID      string        `json:"requestID"`
	OccurredAt     string        `json:"occurredAt"`
	Record         failureRecord `json:"record"`
}

type failureRecord struct {
	MessageID               string            `json:"messageId"`
	ReceiptHandle           string            `json:"receiptHandle"`
	Body                    string            `json:"body"`
	MD5OfBody               string            `json:"md5OfBody"`
	Attributes              map[string]string `json:"attributes"`
	MessageAttributes       any               `json:"messageAttributes"`
	ApproximateReceiveCount int32             `json:"approximateReceiveCount"`
}

func buildFailureEnvelope(mapping model.EventSourceMapping, message sqstypes.Message, errorType, errorMessage string) (failureEnvelope, string) {
	receiveCount := int32(1)
	if raw := message.Attributes[string(sqstypes.MessageSystemAttributeNameApproximateReceiveCount)]; raw != "" {
		_, _ = fmt.Sscanf(raw, "%d", &receiveCount)
	}
	requestID := httpx.NewRequestID()
	envelope := failureEnvelope{
		MappingUUID:    mapping.UUID,
		FunctionArn:    mapping.FunctionArn,
		EventSourceArn: mapping.EventSourceArn,
		ErrorType:      errorType,
		ErrorMessage:   errorMessage,
		RequestID:      requestID,
		OccurredAt:     time.Now().UTC().Format(time.RFC3339Nano),
		Record: failureRecord{
			MessageID:               aws.ToString(message.MessageId),
			ReceiptHandle:           aws.ToString(message.ReceiptHandle),
			Body:                    aws.ToString(message.Body),
			MD5OfBody:               md5Hex(aws.ToString(message.Body)),
			Attributes:              stringMap(message.Attributes),
			MessageAttributes:       message.MessageAttributes,
			ApproximateReceiveCount: receiveCount,
		},
	}
	raw, _ := json.Marshal(envelope)
	return envelope, string(raw)
}

func buildSQSEventPayload(region, eventSourceARN string, messages []sqstypes.Message) ([]byte, error) {
	type messageAttribute struct {
		StringValue      *string  `json:"stringValue,omitempty"`
		BinaryValue      *string  `json:"binaryValue,omitempty"`
		StringListValues []string `json:"stringListValues,omitempty"`
		BinaryListValues []string `json:"binaryListValues,omitempty"`
		DataType         string   `json:"dataType"`
	}
	type record struct {
		MessageID         string                      `json:"messageId"`
		ReceiptHandle     string                      `json:"receiptHandle"`
		Body              string                      `json:"body"`
		Attributes        map[string]string           `json:"attributes"`
		MessageAttributes map[string]messageAttribute `json:"messageAttributes"`
		MD5OfBody         string                      `json:"md5OfBody"`
		EventSource       string                      `json:"eventSource"`
		EventSourceARN    string                      `json:"eventSourceARN"`
		AWSRegion         string                      `json:"awsRegion"`
	}
	payload := struct {
		Records []record `json:"Records"`
	}{Records: make([]record, 0, len(messages))}

	for _, message := range messages {
		convertedAttributes := map[string]messageAttribute{}
		for key, value := range message.MessageAttributes {
			attr := messageAttribute{
				DataType: aws.ToString(value.DataType),
			}
			if value.StringValue != nil {
				attr.StringValue = value.StringValue
			}
			if len(value.BinaryValue) > 0 {
				encoded := base64.StdEncoding.EncodeToString(value.BinaryValue)
				attr.BinaryValue = aws.String(encoded)
			}
			if value.StringListValues != nil {
				attr.StringListValues = value.StringListValues
			}
			if value.BinaryListValues != nil {
				attr.BinaryListValues = make([]string, 0, len(value.BinaryListValues))
				for _, binary := range value.BinaryListValues {
					attr.BinaryListValues = append(attr.BinaryListValues, base64.StdEncoding.EncodeToString(binary))
				}
			}
			convertedAttributes[key] = attr
		}
		payload.Records = append(payload.Records, record{
			MessageID:         aws.ToString(message.MessageId),
			ReceiptHandle:     aws.ToString(message.ReceiptHandle),
			Body:              aws.ToString(message.Body),
			Attributes:        stringMap(message.Attributes),
			MessageAttributes: convertedAttributes,
			MD5OfBody:         md5Hex(aws.ToString(message.Body)),
			EventSource:       "aws:sqs",
			EventSourceARN:    eventSourceARN,
			AWSRegion:         region,
		})
	}
	return json.Marshal(payload)
}

func parsePartialBatchFailures(payload []byte, responseTypes []string) (map[string]struct{}, error) {
	failed := map[string]struct{}{}
	if len(responseTypes) == 0 {
		return failed, nil
	}
	if len(payload) == 0 {
		return nil, fmt.Errorf("empty function response with partial batch failure enabled")
	}
	var response struct {
		BatchItemFailures []struct {
			ItemIdentifier string `json:"itemIdentifier"`
		} `json:"batchItemFailures"`
	}
	if err := json.Unmarshal(payload, &response); err != nil {
		return nil, err
	}
	for _, item := range response.BatchItemFailures {
		if item.ItemIdentifier == "" {
			return nil, fmt.Errorf("batchItemFailures contains an empty itemIdentifier")
		}
		failed[item.ItemIdentifier] = struct{}{}
	}
	return failed, nil
}

func partitionBatch(messages []sqstypes.Message, failed map[string]struct{}) ([]sqstypes.Message, []sqstypes.Message) {
	if len(failed) == 0 {
		return messages, nil
	}
	succeeded := make([]sqstypes.Message, 0, len(messages))
	retry := make([]sqstypes.Message, 0)
	for _, message := range messages {
		if _, ok := failed[aws.ToString(message.MessageId)]; ok {
			retry = append(retry, message)
			continue
		}
		succeeded = append(succeeded, message)
	}
	return succeeded, retry
}

func validateFailedMessageIDs(messages []sqstypes.Message, failed map[string]struct{}) error {
	if len(failed) == 0 {
		return nil
	}
	valid := make(map[string]struct{}, len(messages))
	for _, message := range messages {
		valid[aws.ToString(message.MessageId)] = struct{}{}
	}
	for id := range failed {
		if _, ok := valid[id]; !ok {
			return fmt.Errorf("batchItemFailures contains unknown itemIdentifier %q", id)
		}
	}
	return nil
}

func md5Hex(value string) string {
	sum := md5.Sum([]byte(value))
	return fmt.Sprintf("%x", sum[:])
}

func stringMap[V ~string](input map[string]V) map[string]string {
	out := make(map[string]string, len(input))
	for key, value := range input {
		out[key] = string(value)
	}
	return out
}

func maxDuration(value, fallback time.Duration) time.Duration {
	if value <= 0 {
		return fallback
	}
	return value
}
