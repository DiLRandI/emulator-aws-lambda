package lambda

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"emulator-aws-lambda/internal/auth"
	"emulator-aws-lambda/internal/backend"
	apierrors "emulator-aws-lambda/internal/errors"
	"emulator-aws-lambda/internal/httpx"
	"emulator-aws-lambda/internal/model"
	"emulator-aws-lambda/internal/service/eventsourcemapping"
	"emulator-aws-lambda/internal/service/functions"
	"emulator-aws-lambda/internal/service/invoke"
	"emulator-aws-lambda/internal/storage"
)

type Server struct {
	Auth      auth.Authenticator
	Backend   backend.Executor
	Functions *functions.Service
	Invoke    *invoke.Service
	Mappings  *eventsourcemapping.Service
	Store     storage.Store
	Logger    *slog.Logger
}

func (s Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := httpx.NewRequestID()
	if r.URL.Path == "/healthz" {
		s.handleHealth(w, r, requestID)
		return
	}
	if r.URL.Path == "/_local/v1/failures" {
		s.handleFailures(w, r, requestID)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/2015-03-31/") {
		s.writeError(w, requestID, apierrors.ErrResourceNotFound.WithCause(errText("unknown path")))
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.writeError(w, requestID, apierrors.Internal("failed to read request body", err))
		return
	}
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(body))

	if _, err := s.Auth.Authenticate(r.Context(), r, body); err != nil {
		s.writeError(w, requestID, err)
		return
	}

	switch {
	case strings.HasPrefix(r.URL.Path, "/2015-03-31/functions"):
		s.handleFunctions(w, r, requestID, body)
	case strings.HasPrefix(r.URL.Path, "/2015-03-31/event-source-mappings"):
		s.handleEventSourceMappings(w, r, requestID, body)
	default:
		s.writeError(w, requestID, apierrors.ErrUnsupportedOperation)
	}
}

func (s Server) handleHealth(w http.ResponseWriter, r *http.Request, requestID string) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	status := "ok"
	if err := s.Backend.Ready(ctx); err != nil {
		status = "degraded"
	}
	s.writeJSON(w, http.StatusOK, requestID, map[string]any{"status": status})
}

func (s Server) handleFailures(w http.ResponseWriter, r *http.Request, requestID string) {
	limit := parseInt(r.URL.Query().Get("limit"), 100)
	records, err := s.Store.ListFailureRecords(r.Context(), limit, r.URL.Query().Get("mappingUUID"))
	if err != nil {
		s.writeError(w, requestID, err)
		return
	}
	s.writeJSON(w, http.StatusOK, requestID, map[string]any{"failures": records})
}

func (s Server) handleFunctions(w http.ResponseWriter, r *http.Request, requestID string, body []byte) {
	path := strings.TrimPrefix(r.URL.Path, "/2015-03-31/functions")
	path = strings.TrimPrefix(path, "/")

	switch {
	case path == "" && r.Method == http.MethodGet:
		maxItems := parseInt(r.URL.Query().Get("MaxItems"), 50)
		functions, nextMarker, err := s.Functions.List(r.Context(), maxItems, r.URL.Query().Get("Marker"))
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		response := map[string]any{"Functions": encodeFunctions(functions)}
		if nextMarker != "" {
			response["NextMarker"] = nextMarker
		}
		s.writeJSON(w, http.StatusOK, requestID, response)
	case strings.HasSuffix(path, "/configuration") && r.Method == http.MethodGet:
		identifier, err := url.PathUnescape(strings.TrimSuffix(path, "/configuration"))
		if err != nil {
			s.writeError(w, requestID, apierrors.ErrInvalidParameterValue.WithCause(err))
			return
		}
		function, err := s.Functions.GetConfiguration(r.Context(), identifier)
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		s.writeJSON(w, http.StatusOK, requestID, encodeFunction(function))
	case strings.HasSuffix(path, "/invocations") && r.Method == http.MethodPost:
		identifier, err := url.PathUnescape(strings.TrimSuffix(path, "/invocations"))
		if err != nil {
			s.writeError(w, requestID, apierrors.ErrInvalidParameterValue.WithCause(err))
			return
		}
		_, invokeResp, err := s.Invoke.Invoke(
			r.Context(),
			identifier,
			body,
			r.Header.Get("X-Amz-Invocation-Type"),
			r.Header.Get("X-Amz-Log-Type"),
			r.Header.Get("X-Amz-Client-Context"),
		)
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		if invokeResp.ExecutedVersion != "" {
			w.Header().Set("X-Amz-Executed-Version", invokeResp.ExecutedVersion)
		}
		if invokeResp.FunctionError != "" {
			w.Header().Set("X-Amz-Function-Error", invokeResp.FunctionError)
		}
		if invokeResp.LogResult != "" {
			w.Header().Set("X-Amz-Log-Result", invokeResp.LogResult)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("x-amzn-RequestId", requestID)
		w.WriteHeader(invokeResp.StatusCode)
		if len(invokeResp.Payload) > 0 {
			_, _ = w.Write(invokeResp.Payload)
		}
	default:
		s.writeError(w, requestID, apierrors.ErrUnsupportedOperation)
	}
}

func (s Server) handleEventSourceMappings(w http.ResponseWriter, r *http.Request, requestID string, body []byte) {
	path := strings.TrimPrefix(r.URL.Path, "/2015-03-31/event-source-mappings")
	path = strings.TrimPrefix(path, "/")

	switch {
	case path == "" && r.Method == http.MethodPost:
		var input eventsourcemapping.CreateInput
		if err := json.Unmarshal(body, &input); err != nil {
			s.writeError(w, requestID, apierrors.ErrInvalidRequestContent.WithCause(err))
			return
		}
		mapping, err := s.Mappings.Create(r.Context(), input)
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		s.writeJSON(w, http.StatusCreated, requestID, encodeEventSourceMapping(mapping))
	case path == "" && r.Method == http.MethodGet:
		maxItems := parseInt(r.URL.Query().Get("MaxItems"), 100)
		mappings, nextMarker, err := s.Mappings.List(r.Context(), maxItems, r.URL.Query().Get("Marker"), r.URL.Query().Get("FunctionName"), r.URL.Query().Get("EventSourceArn"))
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		response := map[string]any{"EventSourceMappings": encodeEventSourceMappings(mappings)}
		if nextMarker != "" {
			response["NextMarker"] = nextMarker
		}
		s.writeJSON(w, http.StatusOK, requestID, response)
	case path != "" && r.Method == http.MethodGet:
		uuid, err := url.PathUnescape(path)
		if err != nil {
			s.writeError(w, requestID, apierrors.ErrInvalidParameterValue.WithCause(err))
			return
		}
		mapping, err := s.Mappings.Get(r.Context(), uuid)
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		s.writeJSON(w, http.StatusOK, requestID, encodeEventSourceMapping(mapping))
	case path != "" && r.Method == http.MethodDelete:
		uuid, err := url.PathUnescape(path)
		if err != nil {
			s.writeError(w, requestID, apierrors.ErrInvalidParameterValue.WithCause(err))
			return
		}
		mapping, err := s.Mappings.Delete(r.Context(), uuid)
		if err != nil {
			s.writeError(w, requestID, err)
			return
		}
		s.writeJSON(w, http.StatusOK, requestID, encodeEventSourceMapping(mapping))
	default:
		s.writeError(w, requestID, apierrors.ErrUnsupportedOperation)
	}
}

func (s Server) writeJSON(w http.ResponseWriter, status int, requestID string, payload any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		s.writeError(w, requestID, apierrors.Internal("failed to encode response", err))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("x-amzn-RequestId", requestID)
	w.WriteHeader(status)
	_, _ = w.Write(raw)
}

func (s Server) writeError(w http.ResponseWriter, requestID string, err error) {
	if s.Logger != nil {
		s.Logger.Warn("request failed", "request_id", requestID, "error", err)
	}
	apiErr, ok := apierrors.As(err)
	if !ok {
		apiErr = apierrors.Internal("internal server error", err)
	}
	payload := map[string]any{
		"Message": apiErr.Message,
		"Type":    "User",
		"__type":  apiErr.Code,
	}
	raw, _ := json.Marshal(payload)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("x-amzn-RequestId", requestID)
	w.Header().Set("x-amzn-ErrorType", apiErr.Code)
	w.WriteHeader(apiErr.HTTPStatusCode)
	_, _ = w.Write(raw)
}

func encodeFunction(function model.Function) map[string]any {
	return map[string]any{
		"FunctionName": function.FunctionName,
		"FunctionArn":  function.FunctionArn,
		"Runtime":      function.Runtime,
		"Role":         function.Role,
		"Handler":      function.Handler,
		"CodeSize":     0,
		"Description":  function.Description,
		"Timeout":      function.Timeout,
		"MemorySize":   function.MemorySize,
		"LastModified": function.LastModified.Format("2006-01-02T15:04:05.000-0700"),
		"Version":      "$LATEST",
		"PackageType":  function.PackageType,
	}
}

func encodeFunctions(functions []model.Function) []map[string]any {
	out := make([]map[string]any, 0, len(functions))
	for _, function := range functions {
		out = append(out, encodeFunction(function))
	}
	return out
}

func encodeEventSourceMapping(mapping model.EventSourceMapping) map[string]any {
	payload := map[string]any{
		"UUID":                           mapping.UUID,
		"BatchSize":                      mapping.BatchSize,
		"MaximumBatchingWindowInSeconds": mapping.MaximumBatchingWindowInSeconds,
		"EventSourceArn":                 mapping.EventSourceArn,
		"FunctionArn":                    mapping.FunctionArn,
		"LastModified":                   float64(mapping.UpdatedAt.Unix()),
		"State":                          mapping.State,
		"StateTransitionReason":          mapping.StateTransitionReason,
		"LastProcessingResult":           mapping.LastProcessingResult,
	}
	if len(mapping.FunctionResponseTypes) > 0 {
		payload["FunctionResponseTypes"] = mapping.FunctionResponseTypes
	}
	if mapping.DestinationOnFailureArn != "" {
		payload["DestinationConfig"] = map[string]any{
			"OnFailure": map[string]any{
				"Destination": mapping.DestinationOnFailureArn,
			},
		}
	}
	return payload
}

func encodeEventSourceMappings(mappings []model.EventSourceMapping) []map[string]any {
	out := make([]map[string]any, 0, len(mappings))
	for _, mapping := range mappings {
		out = append(out, encodeEventSourceMapping(mapping))
	}
	return out
}

func parseInt(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}

type textError string

func (e textError) Error() string { return string(e) }

func errText(value string) error {
	return textError(value)
}
