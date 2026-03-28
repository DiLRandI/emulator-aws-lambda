package sam

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	apierrors "emulator-aws-lambda/internal/errors"
	"emulator-aws-lambda/internal/model"
)

type Backend struct {
	baseURL       string
	readinessPath string
	client        *http.Client
}

func New(baseURL, readinessPath string) *Backend {
	return &Backend{
		baseURL:       strings.TrimRight(baseURL, "/"),
		readinessPath: readinessPath,
		client: &http.Client{
			Timeout: 5 * time.Minute,
		},
	}
}

func (b *Backend) Ready(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.baseURL+b.readinessPath, nil)
	if err != nil {
		return err
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return apierrors.ErrRequestRejectedByBackend.WithCause(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= http.StatusInternalServerError {
		return apierrors.ErrRequestRejectedByBackend.WithCause(fmt.Errorf("backend returned status %d", resp.StatusCode))
	}
	return nil
}

func (b *Backend) Invoke(ctx context.Context, request model.InvokeRequest) (model.InvokeResponse, error) {
	target := url.PathEscape(request.Function.BackendTarget)
	endpoint := b.baseURL + "/2015-03-31/functions/" + target + "/invocations"
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(request.Payload))
	if err != nil {
		return model.InvokeResponse{}, err
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if request.InvocationType != "" {
		httpRequest.Header.Set("X-Amz-Invocation-Type", request.InvocationType)
	}
	if request.LogType != "" {
		httpRequest.Header.Set("X-Amz-Log-Type", request.LogType)
	}
	if request.ClientContext != "" {
		httpRequest.Header.Set("X-Amz-Client-Context", request.ClientContext)
	}
	if request.Qualifier != "" {
		query := httpRequest.URL.Query()
		query.Set("Qualifier", request.Qualifier)
		httpRequest.URL.RawQuery = query.Encode()
	}

	resp, err := b.client.Do(httpRequest)
	if err != nil {
		return model.InvokeResponse{}, apierrors.ErrRequestRejectedByBackend.WithCause(err)
	}
	defer resp.Body.Close()

	payload, err := io.ReadAll(resp.Body)
	if err != nil {
		return model.InvokeResponse{}, apierrors.Internal("failed to read backend response", err)
	}
	if resp.StatusCode >= http.StatusBadGateway {
		return model.InvokeResponse{}, apierrors.ErrRequestRejectedByBackend.WithCause(fmt.Errorf("backend returned status %d", resp.StatusCode))
	}

	return model.InvokeResponse{
		StatusCode:      resp.StatusCode,
		ExecutedVersion: resp.Header.Get("X-Amz-Executed-Version"),
		FunctionError:   resp.Header.Get("X-Amz-Function-Error"),
		LogResult:       resp.Header.Get("X-Amz-Log-Result"),
		Payload:         payload,
	}, nil
}
