package functions

import (
	"context"
	"strings"

	apierrors "emulator-aws-lambda/internal/errors"
	"emulator-aws-lambda/internal/model"
	"emulator-aws-lambda/internal/storage"
)

type Service struct {
	store storage.Store
}

func New(store storage.Store) *Service {
	return &Service{store: store}
}

func (s *Service) SyncDiscovered(ctx context.Context, discovered []model.Function) error {
	grouped := map[string][]model.Function{}
	for _, function := range discovered {
		key := function.SourceKind + "\x00" + function.SourcePath
		grouped[key] = append(grouped[key], function)
	}
	for _, group := range grouped {
		if len(group) == 0 {
			continue
		}
		if err := s.store.ReplaceFunctionsForSource(ctx, group[0].SourceKind, group[0].SourcePath, group); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) Resolve(ctx context.Context, identifier string) (model.Function, string, error) {
	name, qualifier := model.ParseFunctionIdentifier(identifier)
	if name == "" {
		return model.Function{}, "", apierrors.ErrInvalidParameterValue.WithCause(errField("FunctionName"))
	}
	if qualifier != "" {
		return model.Function{}, "", apierrors.ErrUnsupportedOperation.WithCause(errText("versions and aliases are not supported in v1"))
	}
	if strings.HasPrefix(identifier, "arn:") || strings.Contains(identifier, ":function:") {
		if function, ok, err := s.store.GetFunctionByARN(ctx, identifier); err != nil {
			return model.Function{}, "", err
		} else if ok {
			return function, qualifier, nil
		}
	}
	function, ok, err := s.store.GetFunctionByName(ctx, name)
	if err != nil {
		return model.Function{}, "", err
	}
	if !ok {
		return model.Function{}, "", apierrors.ErrResourceNotFound.WithCause(errText("function not found"))
	}
	return function, qualifier, nil
}

func (s *Service) GetConfiguration(ctx context.Context, identifier string) (model.Function, error) {
	function, _, err := s.Resolve(ctx, identifier)
	return function, err
}

func (s *Service) List(ctx context.Context, maxItems int, marker string) ([]model.Function, string, error) {
	return s.store.ListFunctions(ctx, maxItems, marker)
}

type fieldError string

func (e fieldError) Error() string { return string(e) }

func errField(field string) error {
	return fieldError(field + " is required")
}

func errText(value string) error {
	return fieldError(value)
}
