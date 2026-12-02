package mtlscabundles

import (
	"testing"
	"time"
)

// setPollInterval shortens the poll interval and returns a function that restores it.
func setPollInterval(d time.Duration) func() {
	prev := pollInterval
	pollInterval = d

	return func() { pollInterval = prev }
}

// ShortenWaits makes the waits fast for tests in package mtlscabundles_test.
func ShortenWaits(t *testing.T) {
	t.Helper()

	prevPoll, prevSettle, prevGrace, prevLookup := pollInterval, uploadSettle, clusterNotFoundGrace, clusterLookupInterval
	pollInterval, uploadSettle, clusterNotFoundGrace, clusterLookupInterval = time.Millisecond, 50*time.Millisecond, 50*time.Millisecond, 0
	t.Cleanup(func() {
		pollInterval, uploadSettle, clusterNotFoundGrace, clusterLookupInterval = prevPoll, prevSettle, prevGrace, prevLookup
	})
}

// NewTestCAPEM returns a self-signed CA certificate and its private key, both PEM-encoded.
func NewTestCAPEM(t *testing.T, commonName string) (string, string) {
	t.Helper()

	return newTestCAPEM(t, commonName)
}
