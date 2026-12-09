package mtlscabundles

import (
	"testing"
	"time"
)

// ShortenWaits makes the waits fast for tests in package mtlscabundles_test.
func ShortenWaits(t *testing.T) {
	t.Helper()

	prevPoll, prevUpload, prevRemoval := pollInterval, uploadTimeout, removalTimeout
	pollInterval, uploadTimeout, removalTimeout = time.Millisecond, time.Second, time.Second
	t.Cleanup(func() {
		pollInterval, uploadTimeout, removalTimeout = prevPoll, prevUpload, prevRemoval
	})
}

// NewTestCAPEM returns a self-signed CA certificate and its private key, both PEM-encoded.
func NewTestCAPEM(t *testing.T, commonName string) (string, string) {
	t.Helper()

	return newTestCAPEM(t, commonName)
}

// NewTestClientPEM returns a client certificate signed by the CA, and its private key.
func NewTestClientPEM(t *testing.T, caCertPEM, caKeyPEM, commonName string) (string, string) {
	t.Helper()

	return newTestClientPEM(t, caCertPEM, caKeyPEM, commonName)
}
