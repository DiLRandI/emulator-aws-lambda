package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	lambdasdk "github.com/aws/aws-sdk-go-v2/service/lambda"
	sqssdk "github.com/aws/aws-sdk-go-v2/service/sqs"
)

const (
	testRegion  = "us-east-1"
	testAccount = "000000000000"
	testAccess  = "test"
	testSecret  = "test"
)

var (
	buildLambdaOnce sync.Once
	buildLambdaErr  error
	buildLambdaPath string

	buildSQSOnce sync.Once
	buildSQSErr  error
	buildSQSPath string
)

type integrationHarness struct {
	t             *testing.T
	sqsBaseURL    string
	lambdaBaseURL string
	lambdaCmd     *exec.Cmd
	lambdaDBPath  string
	staticConfig  string
	sam           *fakeSAM
	sqsCmd        *exec.Cmd
}

func newHarness(t *testing.T, samHandler func(string, []byte) fakeSAMResponse) *integrationHarness {
	t.Helper()
	sam := newFakeSAM(t, samHandler)
	sqsBaseURL, sqsCmd := startSQSProcess(t)
	staticConfig := writeStaticConfig(t)
	lambdaDBPath := filepath.Join(t.TempDir(), "lambda.db")
	lambdaBaseURL, lambdaCmd := startLambdaProcess(t, sam.URL(), staticConfig, lambdaDBPath, sqsBaseURL)
	return &integrationHarness{
		t:             t,
		sqsBaseURL:    sqsBaseURL,
		lambdaBaseURL: lambdaBaseURL,
		lambdaCmd:     lambdaCmd,
		lambdaDBPath:  lambdaDBPath,
		staticConfig:  staticConfig,
		sam:           sam,
		sqsCmd:        sqsCmd,
	}
}

func (h *integrationHarness) restartLambda(t *testing.T) {
	t.Helper()
	if h.lambdaCmd != nil && h.lambdaCmd.Process != nil {
		_ = h.lambdaCmd.Process.Kill()
		_, _ = h.lambdaCmd.Process.Wait()
	}
	baseURL, cmd := startLambdaProcess(t, h.sam.URL(), h.staticConfig, h.lambdaDBPath, h.sqsBaseURL)
	h.lambdaBaseURL = baseURL
	h.lambdaCmd = cmd
}

func (h *integrationHarness) LambdaClient(t *testing.T) *lambdasdk.Client {
	t.Helper()
	return newLambdaClient(t, h.lambdaBaseURL)
}

func (h *integrationHarness) SQSClient(t *testing.T) *sqssdk.Client {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(testRegion),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(testAccess, testSecret, "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg.BaseEndpoint = aws.String(h.sqsBaseURL)
	return sqssdk.NewFromConfig(cfg)
}

func newLambdaClient(t *testing.T, endpoint string) *lambdasdk.Client {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(testRegion),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(testAccess, testSecret, "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg.BaseEndpoint = aws.String(endpoint)
	return lambdasdk.NewFromConfig(cfg)
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Clean(filepath.Join(wd, "..", ".."))
}

func buildLambdaBinary(t *testing.T) string {
	t.Helper()
	buildLambdaOnce.Do(func() {
		tmpDir, err := os.MkdirTemp("", "lambdad-bin-*")
		if err != nil {
			buildLambdaErr = err
			return
		}
		buildLambdaPath = filepath.Join(tmpDir, "lambdad")
		cmd := exec.Command("go", "build", "-o", buildLambdaPath, "./cmd/lambdad")
		cmd.Dir = repoRoot(t)
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildLambdaErr = fmt.Errorf("go build lambdad failed: %w: %s", err, out)
		}
	})
	if buildLambdaErr != nil {
		t.Fatal(buildLambdaErr)
	}
	return buildLambdaPath
}

func buildSQSBinary(t *testing.T) string {
	t.Helper()
	buildSQSOnce.Do(func() {
		root := filepath.Join(repoRoot(t), "..", "emulator-aws-sqs")
		tmpDir, err := os.MkdirTemp("", "sqsd-bin-*")
		if err != nil {
			buildSQSErr = err
			return
		}
		buildSQSPath = filepath.Join(tmpDir, "sqsd")
		cmd := exec.Command("go", "build", "-o", buildSQSPath, "./cmd/sqsd")
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			buildSQSErr = fmt.Errorf("go build sqsd failed: %w: %s", err, out)
		}
	})
	if buildSQSErr != nil {
		t.Fatal(buildSQSErr)
	}
	return buildSQSPath
}

func startLambdaProcess(t *testing.T, samEndpoint, staticConfig, dbPath, sqsEndpoint string) (string, *exec.Cmd) {
	t.Helper()
	return startLambdaProcessInternal(t, samEndpoint, "", staticConfig, dbPath, sqsEndpoint)
}

func startLambdaProcessWithTemplate(t *testing.T, samEndpoint, templatePath, dbPath, sqsEndpoint string) (string, *exec.Cmd) {
	t.Helper()
	return startLambdaProcessInternal(t, samEndpoint, templatePath, "", dbPath, sqsEndpoint)
}

func startLambdaProcessInternal(t *testing.T, samEndpoint, templatePath, staticConfig, dbPath, sqsEndpoint string) (string, *exec.Cmd) {
	t.Helper()
	bin := buildLambdaBinary(t)
	port := reservePort(t)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", dbPath)
	cmd := exec.Command(bin)
	cmd.Dir = repoRoot(t)
	logFile, err := os.Create(filepath.Join(t.TempDir(), "lambdad.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(),
		"LAMBDA_LISTEN_ADDR="+fmt.Sprintf("127.0.0.1:%d", port),
		"LAMBDA_PUBLIC_BASE_URL="+baseURL,
		"LAMBDA_REGION="+testRegion,
		"LAMBDA_ALLOWED_REGIONS="+testRegion,
		"LAMBDA_ACCOUNT_ID="+testAccount,
		"LAMBDA_SQLITE_DSN="+dsn,
		"LAMBDA_AUTH_MODE=strict",
		"LAMBDA_DEFAULT_ACCESS_KEY_ID="+testAccess,
		"LAMBDA_DEFAULT_SECRET_ACCESS_KEY="+testSecret,
		"LAMBDA_SAM_ENDPOINT="+samEndpoint,
		"LAMBDA_SQS_ENDPOINT="+sqsEndpoint,
		"LAMBDA_POLLER_LEASE_DURATION=4s",
		"LAMBDA_POLLER_RENEW_INTERVAL=1s",
		"LAMBDA_POLLER_RECEIVE_WAIT_SECONDS=1",
		"LAMBDA_POLLER_IDLE_SLEEP=100ms",
		"LAMBDA_POLLER_WORKER_JITTER=50ms",
	)
	if templatePath != "" {
		cmd.Env = append(cmd.Env, "LAMBDA_SAM_TEMPLATE="+templatePath)
	}
	if staticConfig != "" {
		cmd.Env = append(cmd.Env, "LAMBDA_STATIC_CONFIG="+staticConfig)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = logFile.Close()
	})
	waitForHTTPReady(t, baseURL+"/healthz")
	return baseURL, cmd
}

func startSQSProcess(t *testing.T) (string, *exec.Cmd) {
	t.Helper()
	bin := buildSQSBinary(t)
	port := reservePort(t)
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", port)
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", filepath.Join(t.TempDir(), "sqs.db"))
	cmd := exec.Command(bin)
	cmd.Dir = filepath.Join(repoRoot(t), "..", "emulator-aws-sqs")
	logFile, err := os.Create(filepath.Join(t.TempDir(), "sqsd.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.Env = append(os.Environ(),
		"SQS_LISTEN_ADDR="+fmt.Sprintf("127.0.0.1:%d", port),
		"SQS_PUBLIC_BASE_URL="+baseURL,
		"SQS_REGION="+testRegion,
		"SQS_ALLOWED_REGIONS="+testRegion,
		"SQS_ACCOUNT_ID="+testAccount,
		"SQS_SQLITE_DSN="+dsn,
		"SQS_AUTH_MODE=strict",
		"SQS_DEFAULT_ACCESS_KEY_ID="+testAccess,
		"SQS_DEFAULT_SECRET_ACCESS_KEY="+testSecret,
		"SQS_CREATE_PROPAGATION=0s",
		"SQS_ATTRIBUTE_PROPAGATION=0s",
		"SQS_RETENTION_PROPAGATION=0s",
		"SQS_LONG_POLL_WAKE_FREQUENCY=50ms",
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
		_ = logFile.Close()
	})
	waitForSQSReady(t, baseURL)
	return baseURL, cmd
}

func waitForHTTPReady(t *testing.T, endpoint string) {
	t.Helper()
	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := client.Get(endpoint)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode < 500 {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("endpoint did not become ready: %s", endpoint)
}

func waitForSQSReady(t *testing.T, endpoint string) {
	t.Helper()
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(),
		awsconfig.WithRegion(testRegion),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider(testAccess, testSecret, "")),
	)
	if err != nil {
		t.Fatal(err)
	}
	cfg.BaseEndpoint = aws.String(endpoint)
	client := sqssdk.NewFromConfig(cfg)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := client.ListQueues(context.Background(), &sqssdk.ListQueuesInput{}); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("sqsd did not become ready: %s", endpoint)
}

func reservePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}

func writeStaticConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "functions.yaml")
	if err := os.WriteFile(path, []byte(`
functions:
  - functionName: demo
    logicalId: DemoFunction
    backendTarget: DemoFunction
    runtime: provided.al2
    handler: bootstrap
    timeout: 3
    memorySize: 128
    packageType: Zip
`), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitFor(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("condition was not met before timeout")
}

type fakeSAMResponse struct {
	StatusCode int
	Headers    map[string]string
	Payload    []byte
}

type fakeSAM struct {
	t       *testing.T
	server  *httptest.Server
	handler func(string, []byte) fakeSAMResponse

	mu          sync.Mutex
	invocations []fakeSAMInvocation
}

type fakeSAMInvocation struct {
	Function string
	Payload  []byte
}

func newFakeSAM(t *testing.T, handler func(string, []byte) fakeSAMResponse) *fakeSAM {
	t.Helper()
	sam := &fakeSAM{
		t:       t,
		handler: handler,
	}
	sam.server = httptest.NewServer(http.HandlerFunc(sam.serveHTTP))
	t.Cleanup(func() {
		sam.server.Close()
	})
	return sam
}

func (s *fakeSAM) URL() string { return s.server.URL }

func (s *fakeSAM) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/2015-03-31/functions/" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"Functions":[]}`))
		return
	}
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/2015-03-31/functions/") || !strings.HasSuffix(r.URL.Path, "/invocations") {
		http.NotFound(w, r)
		return
	}
	target := strings.TrimPrefix(r.URL.Path, "/2015-03-31/functions/")
	target = strings.TrimSuffix(target, "/invocations")
	target, err := url.PathUnescape(strings.Trim(target, "/"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_ = r.Body.Close()

	s.mu.Lock()
	s.invocations = append(s.invocations, fakeSAMInvocation{
		Function: target,
		Payload:  append([]byte(nil), body...),
	})
	s.mu.Unlock()

	response := fakeSAMResponse{
		StatusCode: http.StatusOK,
		Headers:    map[string]string{},
		Payload:    append([]byte(nil), body...),
	}
	if s.handler != nil {
		response = s.handler(target, body)
	}
	for key, value := range response.Headers {
		w.Header().Set(key, value)
	}
	if response.StatusCode == 0 {
		response.StatusCode = http.StatusOK
	}
	w.WriteHeader(response.StatusCode)
	if len(response.Payload) > 0 {
		_, _ = w.Write(response.Payload)
	}
}

func (s *fakeSAM) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.invocations)
}

func (s *fakeSAM) Invocation(i int) fakeSAMInvocation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.invocations[i]
}

func decodeEventPayload(t *testing.T, payload []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(payload, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func prettyJSON(value any) string {
	raw, _ := json.MarshalIndent(value, "", "  ")
	return string(raw)
}

func bodyContainsRecord(payload []byte, expected string) bool {
	var parsed struct {
		Records []struct {
			Body string `json:"body"`
		} `json:"Records"`
	}
	if err := json.Unmarshal(payload, &parsed); err != nil {
		return false
	}
	for _, record := range parsed.Records {
		if record.Body == expected {
			return true
		}
	}
	return false
}

func readAll(resp io.Reader) string {
	raw, _ := io.ReadAll(resp)
	return string(bytes.TrimSpace(raw))
}
