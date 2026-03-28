package errors

import (
	stderrors "errors"
	"fmt"
	"net/http"
)

type APIError struct {
	Code           string
	Message        string
	HTTPStatusCode int
	Cause          error
}

func (e *APIError) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Cause == nil {
		return fmt.Sprintf("%s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Cause)
}

func (e *APIError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e *APIError) WithCause(err error) *APIError {
	if e == nil {
		return nil
	}
	clone := *e
	clone.Cause = err
	return &clone
}

func New(code string, status int, message string) *APIError {
	return &APIError{
		Code:           code,
		Message:        message,
		HTTPStatusCode: status,
	}
}

func Internal(message string, err error) *APIError {
	return &APIError{
		Code:           "InternalFailure",
		Message:        message,
		HTTPStatusCode: http.StatusInternalServerError,
		Cause:          err,
	}
}

func As(err error) (*APIError, bool) {
	var apiErr *APIError
	if stderrors.As(err, &apiErr) {
		return apiErr, true
	}
	return nil, false
}

var (
	ErrInvalidSecurity          = New("InvalidSignatureException", http.StatusForbidden, "The request signature we calculated does not match the signature you provided.")
	ErrInvalidParameterValue    = New("InvalidParameterValueException", http.StatusBadRequest, "One or more parameter values were invalid.")
	ErrResourceNotFound         = New("ResourceNotFoundException", http.StatusNotFound, "The resource specified in the request does not exist.")
	ErrResourceConflict         = New("ResourceConflictException", http.StatusConflict, "The resource already exists, or another operation is in progress.")
	ErrUnsupportedOperation     = New("UnsupportedOperationException", http.StatusBadRequest, "The requested operation is not supported.")
	ErrServiceUnavailable       = New("ServiceException", http.StatusServiceUnavailable, "The service encountered an internal error.")
	ErrTooManyRequests          = New("TooManyRequestsException", http.StatusTooManyRequests, "Too many requests.")
	ErrInvalidRequestContent    = New("InvalidRequestContentException", http.StatusBadRequest, "Could not parse request body into json.")
	ErrPreconditionFailed       = New("PreconditionFailedException", http.StatusBadRequest, "A precondition for the request was not satisfied.")
	ErrRequestRejectedByBackend = New("ResourceNotReadyException", http.StatusBadGateway, "The execution backend is not ready.")
)
