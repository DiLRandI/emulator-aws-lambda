package backend

import (
	"context"

	"emulator-aws-lambda/internal/model"
)

type Executor interface {
	Invoke(context.Context, model.InvokeRequest) (model.InvokeResponse, error)
	Ready(context.Context) error
}
