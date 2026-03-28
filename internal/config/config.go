package config

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	ListenAddr             string
	PublicBaseURL          string
	Region                 string
	AllowedRegions         []string
	AccountID              string
	SQLitePath             string
	DataSource             string
	AuthMode               string
	CredentialsFile        string
	DefaultAccessKeyID     string
	DefaultSecretAccessKey string
	DefaultSessionToken    string
	LogLevel               string

	SAMEndpoint      string
	SAMReadinessPath string
	SAMTemplatePath  string
	StaticConfigPath string
	SQSEndpoint      string

	PollerLeaseDuration time.Duration
	PollerRenewInterval time.Duration
	PollerReceiveWait   int32
	PollerIdleSleep     time.Duration
	PollerWorkerJitter  time.Duration
}

func Load() Config {
	sqlitePath := envOr("LAMBDA_SQLITE_PATH", "lambda.db")
	dataSource := envOr("LAMBDA_SQLITE_DSN", sqliteDSN(sqlitePath))

	cfg := Config{
		ListenAddr:             envOr("LAMBDA_LISTEN_ADDR", ":3002"),
		PublicBaseURL:          envOr("LAMBDA_PUBLIC_BASE_URL", "http://127.0.0.1:3002"),
		Region:                 envOr("LAMBDA_REGION", "us-east-1"),
		AllowedRegions:         splitCSV(envOr("LAMBDA_ALLOWED_REGIONS", "us-east-1")),
		AccountID:              envOr("LAMBDA_ACCOUNT_ID", "000000000000"),
		SQLitePath:             sqlitePath,
		DataSource:             dataSource,
		AuthMode:               envOr("LAMBDA_AUTH_MODE", "strict"),
		CredentialsFile:        envOr("LAMBDA_CREDENTIALS_FILE", ""),
		DefaultAccessKeyID:     envOr("LAMBDA_DEFAULT_ACCESS_KEY_ID", "test"),
		DefaultSecretAccessKey: envOr("LAMBDA_DEFAULT_SECRET_ACCESS_KEY", "test"),
		DefaultSessionToken:    envOr("LAMBDA_DEFAULT_SESSION_TOKEN", ""),
		LogLevel:               envOr("LAMBDA_LOG_LEVEL", "INFO"),
		SAMEndpoint:            envOr("LAMBDA_SAM_ENDPOINT", "http://127.0.0.1:3001"),
		SAMReadinessPath:       envOr("LAMBDA_SAM_READINESS_PATH", "/2015-03-31/functions/"),
		SAMTemplatePath:        envOr("LAMBDA_SAM_TEMPLATE", ""),
		StaticConfigPath:       envOr("LAMBDA_STATIC_CONFIG", ""),
		SQSEndpoint:            envOr("LAMBDA_SQS_ENDPOINT", "http://127.0.0.1:9324"),
		PollerLeaseDuration:    envDuration("LAMBDA_POLLER_LEASE_DURATION", 10*time.Second),
		PollerRenewInterval:    envDuration("LAMBDA_POLLER_RENEW_INTERVAL", 3*time.Second),
		PollerReceiveWait:      int32(envInt("LAMBDA_POLLER_RECEIVE_WAIT_SECONDS", 2)),
		PollerIdleSleep:        envDuration("LAMBDA_POLLER_IDLE_SLEEP", 200*time.Millisecond),
		PollerWorkerJitter:     envDuration("LAMBDA_POLLER_WORKER_JITTER", 250*time.Millisecond),
	}

	flag.StringVar(&cfg.ListenAddr, "listen", cfg.ListenAddr, "listen address")
	flag.StringVar(&cfg.PublicBaseURL, "public-base-url", cfg.PublicBaseURL, "public base URL")
	flag.StringVar(&cfg.Region, "region", cfg.Region, "default region")
	flag.StringVar(&cfg.AccountID, "account-id", cfg.AccountID, "default local account id")
	flag.StringVar(&cfg.SQLitePath, "sqlite-path", cfg.SQLitePath, "sqlite file path")
	flag.StringVar(&cfg.DataSource, "sqlite-dsn", cfg.DataSource, "sqlite DSN")
	flag.StringVar(&cfg.AuthMode, "auth-mode", cfg.AuthMode, "auth mode: strict or bypass")
	flag.StringVar(&cfg.CredentialsFile, "credentials-file", cfg.CredentialsFile, "credentials file")
	flag.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "slog level")
	flag.StringVar(&cfg.SAMEndpoint, "sam-endpoint", cfg.SAMEndpoint, "SAM local start-lambda endpoint")
	flag.StringVar(&cfg.SAMTemplatePath, "sam-template", cfg.SAMTemplatePath, "SAM template path")
	flag.StringVar(&cfg.StaticConfigPath, "static-config", cfg.StaticConfigPath, "static function config path")
	flag.StringVar(&cfg.SQSEndpoint, "sqs-endpoint", cfg.SQSEndpoint, "SQS endpoint")
	flag.Parse()

	cfg.PublicBaseURL = strings.TrimRight(cfg.PublicBaseURL, "/")
	cfg.SAMEndpoint = strings.TrimRight(cfg.SAMEndpoint, "/")
	cfg.SQSEndpoint = strings.TrimRight(cfg.SQSEndpoint, "/")
	if len(cfg.AllowedRegions) == 0 {
		cfg.AllowedRegions = []string{cfg.Region}
	}
	if !flagPassed("sqlite-dsn") && flagPassed("sqlite-path") {
		cfg.DataSource = sqliteDSN(cfg.SQLitePath)
	}
	return cfg
}

func (c Config) Validate() error {
	if c.PublicBaseURL == "" {
		return fmt.Errorf("public base URL is required")
	}
	if c.Region == "" {
		return fmt.Errorf("region is required")
	}
	if c.AccountID == "" {
		return fmt.Errorf("account id is required")
	}
	if c.SAMEndpoint == "" {
		return fmt.Errorf("SAM endpoint is required")
	}
	if c.SQSEndpoint == "" {
		return fmt.Errorf("SQS endpoint is required")
	}
	return nil
}

func envOr(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

func envDuration(key string, fallback time.Duration) time.Duration {
	if raw := os.Getenv(key); raw != "" {
		value, err := time.ParseDuration(raw)
		if err == nil {
			return value
		}
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if raw := os.Getenv(key); raw != "" {
		var value int
		if _, err := fmt.Sscanf(raw, "%d", &value); err == nil {
			return value
		}
	}
	return fallback
}

func splitCSV(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func sqliteDSN(path string) string {
	return fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)", path)
}

func flagPassed(name string) bool {
	prefix := "-" + name
	for _, arg := range os.Args[1:] {
		if arg == prefix || strings.HasPrefix(arg, prefix+"=") {
			return true
		}
	}
	return false
}
