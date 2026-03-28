package eventsourcemapping

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	sqssdk "github.com/aws/aws-sdk-go-v2/service/sqs"
	sqstypes "github.com/aws/aws-sdk-go-v2/service/sqs/types"

	appconfig "emulator-aws-lambda/internal/config"
	apierrors "emulator-aws-lambda/internal/errors"
	"emulator-aws-lambda/internal/model"
	"emulator-aws-lambda/internal/service/functions"
	"emulator-aws-lambda/internal/storage"
)

type ChangeListener interface {
	UpsertMapping(model.EventSourceMapping)
	RemoveMapping(string)
}

type Service struct {
	cfg       appconfig.Config
	store     storage.Store
	functions *functions.Service
	sqs       *sqssdk.Client
	listener  ChangeListener
}

func New(cfg appconfig.Config, store storage.Store, functions *functions.Service, listener ChangeListener) (*Service, error) {
	awsCfg, err := config.LoadDefaultConfig(context.Background(),
		config.WithRegion(cfg.Region),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(cfg.DefaultAccessKeyID, cfg.DefaultSecretAccessKey, cfg.DefaultSessionToken)),
	)
	if err != nil {
		return nil, err
	}
	awsCfg.BaseEndpoint = aws.String(cfg.SQSEndpoint)
	client := sqssdk.NewFromConfig(awsCfg)
	return &Service{
		cfg:       cfg,
		store:     store,
		functions: functions,
		sqs:       client,
		listener:  listener,
	}, nil
}

type CreateInput struct {
	FunctionName                   string   `json:"FunctionName"`
	EventSourceArn                 string   `json:"EventSourceArn"`
	Enabled                        *bool    `json:"Enabled"`
	BatchSize                      *int32   `json:"BatchSize"`
	MaximumBatchingWindowInSeconds *int32   `json:"MaximumBatchingWindowInSeconds"`
	FunctionResponseTypes          []string `json:"FunctionResponseTypes"`
	DestinationConfig              struct {
		OnFailure struct {
			Destination string `json:"Destination"`
		} `json:"OnFailure"`
	} `json:"DestinationConfig"`
}

func (s *Service) Create(ctx context.Context, input CreateInput) (model.EventSourceMapping, error) {
	if input.FunctionName == "" {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("FunctionName is required"))
	}
	if input.EventSourceArn == "" {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("EventSourceArn is required"))
	}
	function, _, err := s.functions.Resolve(ctx, input.FunctionName)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	queueName, ok := model.QueueNameFromARN(input.EventSourceArn)
	if !ok {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("EventSourceArn must be an SQS queue ARN"))
	}

	getURL, err := s.sqs.GetQueueUrl(ctx, &sqssdk.GetQueueUrlInput{QueueName: aws.String(queueName)})
	if err != nil {
		return model.EventSourceMapping{}, apierrors.ErrPreconditionFailed.WithCause(err)
	}
	attrs, err := s.sqs.GetQueueAttributes(ctx, &sqssdk.GetQueueAttributesInput{
		QueueUrl:       getURL.QueueUrl,
		AttributeNames: []sqstypes.QueueAttributeName{sqstypes.QueueAttributeNameVisibilityTimeout, sqstypes.QueueAttributeNameFifoQueue, sqstypes.QueueAttributeNameQueueArn},
	})
	if err != nil {
		return model.EventSourceMapping{}, apierrors.ErrPreconditionFailed.WithCause(err)
	}
	queueARN := attrs.Attributes[string(sqstypes.QueueAttributeNameQueueArn)]
	if queueARN != "" && queueARN != input.EventSourceArn {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("EventSourceArn does not match queue ARN"))
	}
	visibilityTimeout := parseInt32(attrs.Attributes[string(sqstypes.QueueAttributeNameVisibilityTimeout)], 30)
	if function.Timeout > visibilityTimeout {
		return model.EventSourceMapping{}, apierrors.ErrPreconditionFailed.WithCause(fmt.Errorf("function timeout must be less than or equal to queue visibility timeout"))
	}

	batchSize := int32(10)
	if input.BatchSize != nil {
		batchSize = *input.BatchSize
	}
	if batchSize < 1 || batchSize > 10000 {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("BatchSize must be between 1 and 10000"))
	}

	window := int32(0)
	if input.MaximumBatchingWindowInSeconds != nil {
		window = *input.MaximumBatchingWindowInSeconds
	}
	if window < 0 || window > 300 {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("MaximumBatchingWindowInSeconds must be between 0 and 300"))
	}
	if batchSize > 10 && window < 1 {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("MaximumBatchingWindowInSeconds must be at least 1 when BatchSize > 10"))
	}

	responseTypes := input.FunctionResponseTypes
	if len(responseTypes) > 1 || (len(responseTypes) == 1 && responseTypes[0] != "ReportBatchItemFailures") {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("only FunctionResponseTypes=[ReportBatchItemFailures] is supported"))
	}
	destination := input.DestinationConfig.OnFailure.Destination
	if destination != "" && !strings.HasPrefix(destination, "arn:aws:sqs:") {
		return model.EventSourceMapping{}, apierrors.ErrInvalidParameterValue.WithCause(fmt.Errorf("only SQS OnFailure destinations are supported"))
	}

	enabled := true
	if input.Enabled != nil {
		enabled = *input.Enabled
	}
	now := time.Now().UTC()
	mapping := model.EventSourceMapping{
		UUID:                           newUUID(),
		FunctionName:                   function.FunctionName,
		FunctionArn:                    function.FunctionArn,
		EventSourceArn:                 input.EventSourceArn,
		QueueURL:                       aws.ToString(getURL.QueueUrl),
		BatchSize:                      batchSize,
		MaximumBatchingWindowInSeconds: window,
		Enabled:                        enabled,
		FunctionResponseTypes:          responseTypes,
		DestinationOnFailureArn:        destination,
		State:                          stateFromEnabled(enabled),
		StateTransitionReason:          "USER_INITIATED",
		LastProcessingResult:           "",
		QueueVisibilityTimeoutSeconds:  visibilityTimeout,
		FIFO:                           attrs.Attributes[string(sqstypes.QueueAttributeNameFifoQueue)] == "true",
		CreatedAt:                      now,
		UpdatedAt:                      now,
	}
	created, err := s.store.CreateEventSourceMapping(ctx, mapping)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	if s.listener != nil && created.Enabled {
		s.listener.UpsertMapping(created)
	}
	return created, nil
}

func (s *Service) List(ctx context.Context, maxItems int, marker, functionName, eventSourceArn string) ([]model.EventSourceMapping, string, error) {
	if functionName != "" {
		function, _, err := s.functions.Resolve(ctx, functionName)
		if err != nil {
			return nil, "", err
		}
		functionName = function.FunctionName
	}
	return s.store.ListEventSourceMappings(ctx, maxItems, marker, functionName, eventSourceArn)
}

func (s *Service) Get(ctx context.Context, uuid string) (model.EventSourceMapping, error) {
	mapping, ok, err := s.store.GetEventSourceMapping(ctx, uuid)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	if !ok {
		return model.EventSourceMapping{}, apierrors.ErrResourceNotFound.WithCause(fmt.Errorf("event source mapping not found"))
	}
	return mapping, nil
}

func (s *Service) Delete(ctx context.Context, uuid string) (model.EventSourceMapping, error) {
	mapping, ok, err := s.store.DeleteEventSourceMapping(ctx, uuid)
	if err != nil {
		return model.EventSourceMapping{}, err
	}
	if !ok {
		return model.EventSourceMapping{}, apierrors.ErrResourceNotFound.WithCause(fmt.Errorf("event source mapping not found"))
	}
	if s.listener != nil {
		s.listener.RemoveMapping(uuid)
	}
	mapping.State = "Deleting"
	return mapping, nil
}

func stateFromEnabled(enabled bool) string {
	if enabled {
		return "Enabled"
	}
	return "Disabled"
}

func parseInt32(raw string, fallback int32) int32 {
	if raw == "" {
		return fallback
	}
	var out int32
	if _, err := fmt.Sscanf(raw, "%d", &out); err != nil {
		return fallback
	}
	return out
}

func newUUID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "00000000-0000-4000-8000-000000000000"
	}
	raw[6] = (raw[6] & 0x0f) | 0x40
	raw[8] = (raw[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(raw[0:4]),
		hex.EncodeToString(raw[4:6]),
		hex.EncodeToString(raw[6:8]),
		hex.EncodeToString(raw[8:10]),
		hex.EncodeToString(raw[10:16]),
	)
}
