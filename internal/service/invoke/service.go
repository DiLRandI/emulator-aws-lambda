package invoke

import (
	"context"

	"emulator-aws-lambda/internal/backend"
	apierrors "emulator-aws-lambda/internal/errors"
	"emulator-aws-lambda/internal/model"
	"emulator-aws-lambda/internal/service/functions"
)

type Service struct {
	functions *functions.Service
	backend   backend.Executor
}

func New(functions *functions.Service, backend backend.Executor) *Service {
	return &Service{
		functions: functions,
		backend:   backend,
	}
}

func (s *Service) Invoke(ctx context.Context, identifier string, payload []byte, invocationType, logType, clientContext string) (model.Function, model.InvokeResponse, error) {
	function, _, err := s.functions.Resolve(ctx, identifier)
	if err != nil {
		return model.Function{}, model.InvokeResponse{}, err
	}
	if invocationType == "DryRun" {
		return function, model.InvokeResponse{StatusCode: 204}, nil
	}
	if err := s.backend.Ready(ctx); err != nil {
		return model.Function{}, model.InvokeResponse{}, err
	}
	response, err := s.backend.Invoke(ctx, model.InvokeRequest{
		Function:       function,
		Payload:        payload,
		InvocationType: defaultInvocationType(invocationType),
		LogType:        logType,
		ClientContext:  clientContext,
	})
	if err != nil {
		return model.Function{}, model.InvokeResponse{}, err
	}
	return function, response, nil
}

func (s *Service) InvokeBatch(ctx context.Context, function model.Function, payload []byte) (model.InvokeResponse, error) {
	if err := s.backend.Ready(ctx); err != nil {
		return model.InvokeResponse{}, err
	}
	response, err := s.backend.Invoke(ctx, model.InvokeRequest{
		Function:       function,
		Payload:        payload,
		InvocationType: "RequestResponse",
	})
	if err != nil {
		return model.InvokeResponse{}, err
	}
	if response.StatusCode == 0 {
		return model.InvokeResponse{}, apierrors.ErrServiceUnavailable.WithCause(errText("backend returned no status"))
	}
	return response, nil
}

func defaultInvocationType(value string) string {
	if value == "" {
		return "RequestResponse"
	}
	return value
}

type textError string

func (e textError) Error() string { return string(e) }

func errText(value string) error {
	return textError(value)
}
