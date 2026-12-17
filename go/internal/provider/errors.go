package provider

import (
	"errors"
	"fmt"

	"javsp-go/internal/crawlkit"
)

// Kind mirrors the Python exception family in javsp/web/exceptions.py plus
// transport failures. String values double as the stable event/health vocabulary.
type Kind string

const (
	KindNotFound        Kind = "not_found"
	KindDuplicate       Kind = "duplicate"
	KindBlocked         Kind = "blocked"
	KindChallenge       Kind = "challenge_required"
	KindManualDeferred  Kind = "manual_deferred"
	KindPermission      Kind = "permission"
	KindCredential      Kind = "credential"
	KindWebsite         Kind = "website"
	KindInvalidResponse Kind = "invalid_response"
	KindOther           Kind = "other"
	KindNetwork         Kind = "network"
)

// CrawlError is the single error type crossing provider, runner and health
// classification boundaries (plan 4.3). Reason carries the user-visible
// Python-compatible message and is what events emit.
type CrawlError struct {
	Crawler    string
	Kind       Kind
	StatusCode int
	Retryable  bool
	Reason     string
	cause      error
}

// Unwrap lets health classification inspect wrapped transport errors.
func (e *CrawlError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

// Error implements error.
func (e *CrawlError) Error() string {
	if e == nil {
		return ""
	}
	if e.Reason != "" {
		return e.Reason
	}
	return string(e.Kind)
}

// ErrorKind exposes the kind to crawlkit.ClassifyException without an import cycle.
func (e *CrawlError) ErrorKind() string { return string(e.Kind) }

// HTTPStatus exposes the response status code to health classification.
func (e *CrawlError) HTTPStatus() int { return e.StatusCode }

// RetryableError reports whether the runner may retry this error.
func (e *CrawlError) RetryableError() bool { return e.Retryable }

// HealthStatus maps the crawl error to the shared health status vocabulary.
func (e *CrawlError) HealthStatus() string {
	if e == nil {
		return "other"
	}
	return crawlkit.ClassifyException(e)
}

// NewCrawlError builds a CrawlError with kind-derived retryability.
func NewCrawlError(crawler string, kind Kind, statusCode int, reason string) *CrawlError {
	return &CrawlError{
		Crawler: crawler, Kind: kind, StatusCode: statusCode,
		Retryable: kind == KindNetwork, Reason: reason,
	}
}

// NotFoundError mirrors MovieNotFoundError.__str__.
func NotFoundError(crawler, avid string) *CrawlError {
	reason := fmt.Sprintf("%s: 未找到影片: '%s'", crawler, avid)
	return &CrawlError{Crawler: crawler, Kind: KindNotFound, Reason: reason}
}

// DuplicateError mirrors MovieDuplicateError.__str__.
func DuplicateError(crawler, avid string, count int) *CrawlError {
	reason := fmt.Sprintf("%s: '%s': 存在%d个完全匹配目标番号的搜索结果", crawler, avid, count)
	return &CrawlError{Crawler: crawler, Kind: KindDuplicate, Reason: reason}
}

// BlockedError mirrors SiteBlocked.
func BlockedError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindBlocked, Reason: reason}
}

// ChallengeError mirrors BrowserChallengeError (a SiteBlocked subclass).
func ChallengeError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindChallenge, Reason: reason}
}

// ManualDeferredError mirrors ManualVerificationDeferred.
func ManualDeferredError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindManualDeferred, Reason: reason}
}

// PermissionError mirrors SitePermissionError.
func PermissionError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindPermission, Reason: reason}
}

// CredentialError mirrors CredentialError.
func CredentialError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindCredential, Reason: reason}
}

// WebsiteError mirrors WebsiteError.
func WebsiteError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindWebsite, Reason: reason}
}

// InvalidResponseError mirrors parse-time ValueError/KeyError/AttributeError
// (health.py classify_exception maps them to invalid_response).
func InvalidResponseError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindInvalidResponse, Reason: reason}
}

// OtherError mirrors OtherError / unclassified parser failures.
func OtherError(crawler, reason string) *CrawlError {
	return &CrawlError{Crawler: crawler, Kind: KindOther, Reason: reason}
}

// NetworkError wraps a transport failure; Retryable is true unless the caller
// overrides it (TLS failures and blacklisted statuses are not retryable).
func NetworkError(crawler string, statusCode int, err error) *CrawlError {
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	return &CrawlError{
		Crawler: crawler, Kind: KindNetwork, StatusCode: statusCode,
		Retryable: true, Reason: reason, cause: err,
	}
}

// AsCrawlError extracts a *CrawlError from an error chain, or converts a
// generic error into KindOther.
func AsCrawlError(crawler string, err error) *CrawlError {
	if err == nil {
		return nil
	}
	var crawlErr *CrawlError
	if errors.As(err, &crawlErr) {
		return crawlErr
	}
	var statusErr *crawlkit.HTTPStatusError
	if errors.As(err, &statusErr) {
		ce := &CrawlError{
			Crawler: crawler, Kind: KindNetwork, StatusCode: statusErr.StatusCode,
			Reason: statusErr.Error(),
		}
		if crawlkit.NonRetryableStatus(statusErr.StatusCode) || statusErr.TLSFailure {
			ce.Retryable = false
		} else {
			ce.Retryable = true
		}
		return ce
	}
	return &CrawlError{Crawler: crawler, Kind: KindOther, Reason: err.Error()}
}
