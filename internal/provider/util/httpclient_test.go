package util_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPClientStatusOK(t *testing.T) {
	body := []byte("fizz")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, err := w.Write(body)
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client := util.NewHTTPClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	result, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, body, result)
}

func TestHTTPClientStatusInternalServerError(t *testing.T) {
	body := []byte("fizz")
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusInternalServerError)
		_, err := w.Write(body)
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client := util.NewHTTPClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	_, err = client.Do(req) //nolint: bodyclose
	require.ErrorContains(t, err, string(body), "returns an error on 500s")
	require.ErrorContains(t, err, http.StatusText(http.StatusInternalServerError))
	require.Greater(t, attempts, 1, "retries 500s")
}

func TestHTTPClientStatusConflict(t *testing.T) {
	body := []byte("insufficient credits")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, err := w.Write(body)
		require.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	client := util.NewHTTPClient()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.NoError(t, err, "returns no error and a body on not 500s")
	defer resp.Body.Close()
	result, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, body, result)
}

func TestHandleError(t *testing.T) {
	readErr := errors.New("failed to read")
	extra := errors.New("extra")
	numTries := 3
	_, err := util.HandleError(&http.Response{Body: io.NopCloser(iotest.ErrReader(readErr))}, extra, numTries) //nolint: bodyclose
	require.ErrorContains(t, err, readErr.Error())
	require.ErrorContains(t, err, extra.Error())
	require.ErrorContains(t, err, strconv.Itoa(numTries))
}

func TestTimeout(t *testing.T) {
	var wg sync.WaitGroup
	wg.Add(1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		wg.Wait() // Hanging here to trigger timeout.
	}))
	t.Cleanup(server.Close)
	t.Cleanup(func() { wg.Done() }) // Letting the server terminate.

	client := util.NewClientWithTimeout(time.Second)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := client.Do(req)
	require.ErrorContains(t, err, "Client.Timeout exceeded")

	if resp != nil {
		defer resp.Body.Close()
	}
}

// newCountingServer replies with the given statuses in order, repeating the
// last one, and counts requests. Retry-After: 0 keeps retries of 429 and 503 fast.
func newCountingServer(t *testing.T, statuses ...int) (*httptest.Server, *atomic.Int32) {
	t.Helper()

	var attempts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(attempts.Add(1))
		status := statuses[min(n, len(statuses))-1]
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(status)
		_, err := w.Write([]byte(http.StatusText(status)))
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)

	return server, &attempts
}

func doRequest(t *testing.T, method, url string) (*http.Response, error) {
	t.Helper()

	req, err := http.NewRequestWithContext(t.Context(), method, url, strings.NewReader("{}"))
	require.NoError(t, err)

	resp, err := util.NewHTTPClient().Do(req)
	if resp != nil {
		t.Cleanup(func() { resp.Body.Close() })
	}

	return resp, err
}

func TestHTTPClientDoesNotRetryPostOn5xx(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			server, attempts := newCountingServer(t, status, http.StatusCreated)

			_, err := doRequest(t, http.MethodPost, server.URL) //nolint: bodyclose
			require.ErrorContains(t, err, http.StatusText(status), "returns the server response as the error")
			require.Equal(t, int32(1), attempts.Load(), "a retried POST can create a duplicate resource")
		})
	}
}

func TestHTTPClientRetriesPostOnTooManyRequests(t *testing.T) {
	server, attempts := newCountingServer(t, http.StatusTooManyRequests, http.StatusCreated)

	resp, err := doRequest(t, http.MethodPost, server.URL) //nolint: bodyclose
	require.NoError(t, err)
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.Equal(t, int32(2), attempts.Load(), "429 means the server did not process the request")
}

func TestHTTPClientRetriesOtherMethodsOn5xx(t *testing.T) {
	for _, method := range []string{http.MethodGet, http.MethodPatch, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			server, attempts := newCountingServer(t, http.StatusServiceUnavailable, http.StatusOK)

			resp, err := doRequest(t, method, server.URL) //nolint: bodyclose
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, int32(2), attempts.Load())
		})
	}
}

func TestPostRetryPolicy(t *testing.T) {
	dialErr := &url.Error{Op: "Post", URL: "https://example.com", Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}}
	readErr := &url.Error{Op: "Post", URL: "https://example.com", Err: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}}
	dnsErr := &url.Error{Op: "Post", URL: "https://example.com", Err: &net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "example.com"}}}

	tests := []struct {
		name      string
		canceled  bool
		status    int
		err       error
		wantRetry bool
		wantErr   bool
	}{
		{name: "connection refused", err: dialErr, wantRetry: true},
		{name: "DNS failure", err: dnsErr, wantRetry: true},
		{name: "connection reset after send", err: readErr},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF},
		{name: "context canceled", canceled: true, err: dialErr, wantErr: true},
		{name: "429", status: http.StatusTooManyRequests, wantRetry: true},
		{name: "500", status: http.StatusInternalServerError, wantErr: true},
		{name: "503", status: http.StatusServiceUnavailable, wantErr: true},
		{name: "invalid status 0", status: 0, wantErr: true},
		{name: "201", status: http.StatusCreated},
		{name: "409", status: http.StatusConflict},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var resp *http.Response
			if tt.err == nil {
				resp = &http.Response{StatusCode: tt.status, Status: strconv.Itoa(tt.status)}
			}

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.canceled {
				cancel()
			}

			retry, err := util.PostRetryPolicy(ctx, resp, tt.err)
			require.Equal(t, tt.wantRetry, retry)
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
