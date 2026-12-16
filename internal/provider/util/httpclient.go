package util

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/hashicorp/go-retryablehttp"
)

const (
	respReadLimit  = int64(4096)
	defaultTimeout = 15 * time.Minute // Generous timeout to ensure no hanging forever.
)

// NewHTTPClient creates an HTTP client for the Terraform provider.
func NewHTTPClient() *http.Client {
	return NewClientWithTimeout(defaultTimeout)
}

func NewClientWithTimeout(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: methodRetryTransport{
			post:  &retryablehttp.RoundTripper{Client: newRetryClient(PostRetryPolicy)},
			other: &retryablehttp.RoundTripper{Client: newRetryClient(retryablehttp.DefaultRetryPolicy)},
		},
	}
}

func newRetryClient(policy retryablehttp.CheckRetry) *retryablehttp.Client {
	client := retryablehttp.NewClient()
	client.ErrorHandler = HandleError
	client.CheckRetry = policy

	return client
}

// methodRetryTransport picks the retry policy by method because CheckRetry
// receives the request context but not the request.
type methodRetryTransport struct {
	post  http.RoundTripper
	other http.RoundTripper
}

func (t methodRetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost {
		return t.post.RoundTrip(req)
	}

	return t.other.RoundTrip(req)
}

// PostRetryPolicy retries a POST only when the server did not process it.
// A 5xx or a dropped connection can follow a successful create, and resending
// the request would then create a duplicate resource that Terraform does not track.
// PATCH, PUT, and DELETE keep the default policy because repeating them does
// not create anything.
func PostRetryPolicy(ctx context.Context, resp *http.Response, err error) (bool, error) {
	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	if err != nil {
		return requestNotSent(err), nil
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		return true, nil
	}

	if resp.StatusCode == 0 || resp.StatusCode >= 500 {
		// Returning an error routes the response through HandleError, so the
		// message matches the one for exhausted retries.
		return false, fmt.Errorf("unexpected HTTP status %s", resp.Status)
	}

	return false, nil
}

// requestNotSent reports errors raised before the request reached the server:
// DNS resolution and connection setup.
func requestNotSent(err error) bool {
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}

	var opErr *net.OpError

	return errors.As(err, &opErr) && opErr.Op == "dial"
}

var _ retryablehttp.ErrorHandler = HandleError

// HandleError overrides the default behavior of the library
// by exposing the underlying issue because the underlying issue may be useful, e.g.,
// a customer running out of credits and still closing the body.
//
// This function is called if retries are expired, or if PostRetryPolicy stops
// on the first 5xx, containing the last status from the http library. If not
// specified, default behavior for the library is to close the body and return
// an error indicating how many tries were attempted.
//
// The function is called only when the server returns 5xx or the request fails.
func HandleError(resp *http.Response, ierr error, numTries int) (*http.Response, error) {
	if resp == nil {
		return nil, maybeWithExtraError(fmt.Sprintf("giving up after %d attempts, unable to read response body", numTries), ierr)
	}

	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, respReadLimit))
	if err != nil {
		result := fmt.Sprintf("giving up after %d attempts, unable to read response body, status code: %s, error: %s", numTries, http.StatusText(resp.StatusCode), err)

		return nil, maybeWithExtraError(result, ierr)
	}

	result := fmt.Sprintf("giving up after %d attempts, unexpected status code: %s, response: %s", numTries, http.StatusText(resp.StatusCode), body)

	return nil, maybeWithExtraError(result, ierr)
}

func maybeWithExtraError(main string, extra error) error {
	if extra == nil {
		return errors.New(main)
	}

	return fmt.Errorf("%s: %w", main, extra)
}
