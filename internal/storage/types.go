package storage

import (
	"context"
	"time"

	"emulator-aws-lambda/internal/model"
)

type Store interface {
	Close() error
	Init(context.Context) error

	ReplaceFunctionsForSource(context.Context, string, string, []model.Function) error
	UpsertFunction(context.Context, model.Function) (model.Function, error)
	ListFunctions(context.Context, int, string) ([]model.Function, string, error)
	GetFunctionByName(context.Context, string) (model.Function, bool, error)
	GetFunctionByARN(context.Context, string) (model.Function, bool, error)

	CreateEventSourceMapping(context.Context, model.EventSourceMapping) (model.EventSourceMapping, error)
	UpdateEventSourceMapping(context.Context, model.EventSourceMapping) error
	UpdateEventSourceMappingState(context.Context, string, string, string, string, time.Time) error
	GetEventSourceMapping(context.Context, string) (model.EventSourceMapping, bool, error)
	ListEventSourceMappings(context.Context, int, string, string, string) ([]model.EventSourceMapping, string, error)
	ListEnabledEventSourceMappings(context.Context) ([]model.EventSourceMapping, error)
	DeleteEventSourceMapping(context.Context, string) (model.EventSourceMapping, bool, error)

	AcquirePollerLease(context.Context, string, string, time.Duration, time.Time) (bool, error)
	RenewPollerLease(context.Context, string, string, time.Duration, time.Time) (bool, error)
	ReleasePollerLease(context.Context, string, string) error

	InsertFailureRecord(context.Context, model.FailureRecord) (model.FailureRecord, error)
	ListFailureRecords(context.Context, int, string) ([]model.FailureRecord, error)
}
