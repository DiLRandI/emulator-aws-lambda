package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"emulator-aws-lambda/internal/clock"
	apierrors "emulator-aws-lambda/internal/errors"
)

type Credential struct {
	AccessKeyID     string     `json:"accessKeyId"`
	SecretAccessKey string     `json:"secretAccessKey"`
	SessionToken    string     `json:"sessionToken,omitempty"`
	AccountID       string     `json:"accountId"`
	ExpiresAt       *time.Time `json:"expiresAt,omitempty"`
}

type Registry struct {
	credentials map[string]Credential
}

func NewRegistry(defaultAccountID string, seed ...Credential) *Registry {
	registry := &Registry{credentials: map[string]Credential{}}
	cred := Credential{
		AccessKeyID:     "test",
		SecretAccessKey: "test",
		AccountID:       defaultAccountID,
	}
	if len(seed) > 0 {
		cred = seed[0]
		if cred.AccessKeyID == "" {
			cred.AccessKeyID = "test"
		}
		if cred.SecretAccessKey == "" {
			cred.SecretAccessKey = "test"
		}
		if cred.AccountID == "" {
			cred.AccountID = defaultAccountID
		}
	}
	registry.Put(cred)
	return registry
}

func (r *Registry) Put(cred Credential) {
	if r.credentials == nil {
		r.credentials = map[string]Credential{}
	}
	r.credentials[cred.AccessKeyID] = cred
}

func (r *Registry) Get(accessKeyID string) (Credential, bool) {
	cred, ok := r.credentials[accessKeyID]
	return cred, ok
}

func (r *Registry) LoadFile(path string) error {
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	var direct []Credential
	if err := json.Unmarshal(raw, &direct); err == nil {
		for _, cred := range direct {
			r.Put(cred)
		}
		return nil
	}

	var wrapped struct {
		Credentials []Credential `json:"credentials"`
	}
	if err := json.Unmarshal(raw, &wrapped); err != nil {
		return err
	}
	for _, cred := range wrapped.Credentials {
		r.Put(cred)
	}
	return nil
}

type Identity struct {
	AccessKeyID string
	AccountID   string
	Region      string
	Service     string
}

type Authenticator interface {
	Authenticate(context.Context, *http.Request, []byte) (Identity, error)
}

type Mode string

const (
	ModeStrict Mode = "strict"
	ModeBypass Mode = "bypass"
)

type Service struct {
	mode           Mode
	clock          clock.Clock
	registry       *Registry
	allowedRegions map[string]struct{}
	fallbackRegion string
	accountID      string
}

func NewService(mode string, clk clock.Clock, registry *Registry, allowedRegions []string, fallbackRegion, accountID string) *Service {
	allowed := make(map[string]struct{}, len(allowedRegions))
	for _, region := range allowedRegions {
		allowed[region] = struct{}{}
	}
	return &Service{
		mode:           Mode(mode),
		clock:          clk,
		registry:       registry,
		allowedRegions: allowed,
		fallbackRegion: fallbackRegion,
		accountID:      accountID,
	}
}

func (s *Service) Authenticate(_ context.Context, r *http.Request, body []byte) (Identity, error) {
	if s.mode == ModeBypass {
		return Identity{
			AccessKeyID: "bypass",
			AccountID:   s.accountID,
			Region:      s.fallbackRegion,
			Service:     "lambda",
		}, nil
	}

	authz := r.Header.Get("Authorization")
	if authz == "" {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("missing Authorization header"))
	}
	if !strings.HasPrefix(authz, "AWS4-HMAC-SHA256 ") {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("unsupported authorization algorithm"))
	}

	fields := parseAuthFields(strings.TrimPrefix(authz, "AWS4-HMAC-SHA256 "))
	credentialValue := fields["Credential"]
	signedHeadersValue := fields["SignedHeaders"]
	signatureValue := fields["Signature"]
	if credentialValue == "" || signedHeadersValue == "" || signatureValue == "" {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("malformed authorization header"))
	}

	scope, err := parseCredentialScope(credentialValue)
	if err != nil {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(err)
	}

	cred, ok := s.registry.Get(scope.AccessKeyID)
	if !ok {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("unknown access key"))
	}
	if cred.SessionToken != "" && cred.SessionToken != r.Header.Get("X-Amz-Security-Token") {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("invalid session token"))
	}
	if cred.ExpiresAt != nil && s.clock.Now().UTC().After(cred.ExpiresAt.UTC()) {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("credential expired"))
	}

	amzDate := r.Header.Get("X-Amz-Date")
	if amzDate == "" {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("missing X-Amz-Date"))
	}
	requestTime, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(err)
	}
	if err := s.validateScope(scope, requestTime); err != nil {
		return Identity{}, err
	}

	canonicalRequest, err := buildCanonicalRequest(r, body, strings.Split(signedHeadersValue, ";"))
	if err != nil {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(err)
	}
	stringToSign := buildStringToSign(requestTime, scope, canonicalRequest)
	expectedSignature := signStringToSign(cred.SecretAccessKey, scope, stringToSign)
	if subtle.ConstantTimeCompare([]byte(signatureValue), []byte(expectedSignature)) != 1 {
		return Identity{}, apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("signature mismatch"))
	}

	return Identity{
		AccessKeyID: scope.AccessKeyID,
		AccountID:   cred.AccountID,
		Region:      scope.Region,
		Service:     scope.Service,
	}, nil
}

type credentialScope struct {
	AccessKeyID string
	Date        string
	Region      string
	Service     string
}

func parseAuthFields(raw string) map[string]string {
	fields := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		pair := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(pair) == 2 {
			fields[pair[0]] = strings.Trim(pair[1], " ")
		}
	}
	return fields
}

func parseCredentialScope(raw string) (credentialScope, error) {
	parts := strings.Split(raw, "/")
	if len(parts) < 5 {
		return credentialScope{}, fmt.Errorf("invalid credential scope")
	}
	return credentialScope{
		AccessKeyID: parts[0],
		Date:        parts[1],
		Region:      parts[2],
		Service:     parts[3],
	}, nil
}

func (s *Service) validateScope(scope credentialScope, requestTime time.Time) error {
	if scope.Service != "lambda" {
		return apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("unexpected signing service %q", scope.Service))
	}
	if _, ok := s.allowedRegions[scope.Region]; !ok {
		return apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("unexpected signing region %q", scope.Region))
	}
	now := s.clock.Now().UTC()
	if requestTime.Before(now.Add(-15*time.Minute)) || requestTime.After(now.Add(15*time.Minute)) {
		return apierrors.ErrInvalidSecurity.WithCause(fmt.Errorf("request time skew too large"))
	}
	return nil
}

func buildCanonicalRequest(r *http.Request, body []byte, signedHeaders []string) (string, error) {
	headers := make([]string, 0, len(signedHeaders))
	for _, header := range signedHeaders {
		header = strings.ToLower(strings.TrimSpace(header))
		if header == "" {
			continue
		}
		value := strings.TrimSpace(r.Header.Get(header))
		if header == "host" && value == "" {
			value = r.Host
		}
		headers = append(headers, header+":"+normalizeSpaces(value))
	}
	sort.Strings(headers)

	queryParts := make([]string, 0, len(r.URL.Query()))
	for key, values := range r.URL.Query() {
		sort.Strings(values)
		for _, value := range values {
			queryParts = append(queryParts, awsURLEncode(key)+"="+awsURLEncode(value))
		}
	}
	sort.Strings(queryParts)

	payloadHash := r.Header.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		sum := sha256.Sum256(body)
		payloadHash = hex.EncodeToString(sum[:])
	}

	return strings.Join([]string{
		r.Method,
		canonicalURI(r.URL.Path),
		strings.Join(queryParts, "&"),
		strings.Join(headers, "\n") + "\n",
		strings.Join(sortedHeaders(signedHeaders), ";"),
		payloadHash,
	}, "\n"), nil
}

func buildStringToSign(requestTime time.Time, scope credentialScope, canonicalRequest string) string {
	sum := sha256.Sum256([]byte(canonicalRequest))
	return strings.Join([]string{
		"AWS4-HMAC-SHA256",
		requestTime.UTC().Format("20060102T150405Z"),
		strings.Join([]string{scope.Date, scope.Region, scope.Service, "aws4_request"}, "/"),
		hex.EncodeToString(sum[:]),
	}, "\n")
}

func signStringToSign(secret string, scope credentialScope, stringToSign string) string {
	dateKey := hmacSHA256([]byte("AWS4"+secret), scope.Date)
	regionKey := hmacSHA256(dateKey, scope.Region)
	serviceKey := hmacSHA256(regionKey, scope.Service)
	signingKey := hmacSHA256(serviceKey, "aws4_request")
	return hex.EncodeToString(hmacSHA256(signingKey, stringToSign))
}

func hmacSHA256(key []byte, value string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(value))
	return mac.Sum(nil)
}

func sortedHeaders(signedHeaders []string) []string {
	out := make([]string, 0, len(signedHeaders))
	for _, header := range signedHeaders {
		header = strings.ToLower(strings.TrimSpace(header))
		if header != "" {
			out = append(out, header)
		}
	}
	sort.Strings(out)
	return out
}

func normalizeSpaces(value string) string {
	return strings.Join(strings.Fields(value), " ")
}

func canonicalURI(path string) string {
	if path == "" {
		return "/"
	}
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = awsURLEncode(part)
	}
	joined := strings.Join(parts, "/")
	if !strings.HasPrefix(joined, "/") {
		return "/" + joined
	}
	return joined
}

func awsURLEncode(value string) string {
	const hexChars = "0123456789ABCDEF"
	var builder strings.Builder
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' || ch == '.' || ch == '~' {
			builder.WriteByte(ch)
			continue
		}
		builder.WriteByte('%')
		builder.WriteByte(hexChars[ch>>4])
		builder.WriteByte(hexChars[ch&15])
	}
	return builder.String()
}
