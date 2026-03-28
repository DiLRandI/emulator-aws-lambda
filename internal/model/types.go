package model

import "time"

type Function struct {
	FunctionName string
	FunctionArn  string
	LogicalID    string

	BackendType   string
	BackendTarget string

	Runtime     string
	Handler     string
	Role        string
	Description string
	PackageType string

	Timeout    int32
	MemorySize int32

	SourceKind string
	SourcePath string

	LastModified time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

type EventSourceMapping struct {
	UUID                           string
	FunctionName                   string
	FunctionArn                    string
	EventSourceArn                 string
	QueueURL                       string
	BatchSize                      int32
	MaximumBatchingWindowInSeconds int32
	Enabled                        bool
	FunctionResponseTypes          []string
	DestinationOnFailureArn        string
	State                          string
	StateTransitionReason          string
	LastProcessingResult           string
	QueueVisibilityTimeoutSeconds  int32
	FIFO                           bool
	CreatedAt                      time.Time
	UpdatedAt                      time.Time
}

type PollerLease struct {
	MappingUUID    string
	OwnerID        string
	LeaseExpiresAt time.Time
	LastRenewedAt  time.Time
}

type FailureRecord struct {
	ID             int64
	MappingUUID    string
	FunctionArn    string
	EventSourceArn string
	DestinationArn string
	Outcome        string
	ErrorType      string
	ErrorMessage   string
	RequestID      string
	MessageID      string
	ReceiveCount   int32
	PayloadJSON    string
	CreatedAt      time.Time
}

type InvokeRequest struct {
	Function       Function
	Payload        []byte
	InvocationType string
	LogType        string
	ClientContext  string
	Qualifier      string
}

type InvokeResponse struct {
	StatusCode      int
	ExecutedVersion string
	FunctionError   string
	LogResult       string
	Payload         []byte
}
