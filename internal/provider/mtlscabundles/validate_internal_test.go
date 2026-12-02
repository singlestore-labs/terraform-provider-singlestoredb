package mtlscabundles

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidateBundle(t *testing.T) {
	ca1, key1 := newTestCAPEM(t, "ca-1")
	ca2, _ := newTestCAPEM(t, "ca-2")

	tests := []struct {
		name    string
		bundle  string
		wantErr string
	}{
		{name: "single certificate", bundle: ca1},
		{name: "no trailing newline", bundle: strings.TrimSuffix(ca1, "\n")},
		{name: "two certificates", bundle: ca1 + ca2},
		{name: "CRLF line endings", bundle: strings.ReplaceAll(ca1+ca2, "\n", "\r\n")},
		{name: "comment between certificates", bundle: ca1 + "# second CA\n" + ca2},
		{name: "text after the last certificate", bundle: ca1 + "trailing text\n"},
		{name: "empty", bundle: "", wantErr: "empty"},
		{name: "leading newline", bundle: "\n" + ca1, wantErr: "must start with"},
		{name: "not PEM", bundle: "not a pem", wantErr: "must start with"},
		{name: "non-ASCII", bundle: ca1 + "# café\n", wantErr: "ASCII"},
		{name: "private key appended", bundle: ca1 + key1, wantErr: `PEM block 2 is "EC PRIVATE KEY"`},
		{
			name:    "malformed certificate",
			bundle:  "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n",
			wantErr: "PEM block 1 is not a valid certificate",
		},
		{
			name:    "certificate header without a decodable block",
			bundle:  "-----BEGIN CERTIFICATE-----\nnot base64\n",
			wantErr: "1 of 1 PEM blocks could not be decoded",
		},
		{
			name:    "truncated block after a certificate",
			bundle:  ca1 + "-----BEGIN CERTIFICATE-----\nMIIB\n",
			wantErr: "1 of 2 PEM blocks could not be decoded",
		},
		{
			name:    "block with invalid base64 after a certificate",
			bundle:  ca1 + "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n",
			wantErr: "1 of 2 PEM blocks could not be decoded",
		},
		{
			name:    "undecodable block between certificates",
			bundle:  ca1 + "-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n" + ca2,
			wantErr: "1 of 3 PEM blocks could not be decoded",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBundle(tt.bundle)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestSameCertificates(t *testing.T) {
	ca1, _ := newTestCAPEM(t, "ca-1")
	ca2, _ := newTestCAPEM(t, "ca-2")

	require.True(t, sameCertificates(ca1, ca1))
	require.True(t, sameCertificates(ca1, strings.TrimSuffix(ca1, "\n")))
	require.True(t, sameCertificates(ca1+ca2, strings.ReplaceAll(ca1+"# comment\n"+ca2, "\n", "\r\n")))
	require.False(t, sameCertificates(ca1, ca2))
	require.False(t, sameCertificates(ca1+ca2, ca2+ca1), "order matters")
	require.False(t, sameCertificates(ca1, ca1+ca2))
	require.False(t, sameCertificates("", ""), "an empty bundle is never the same")
	require.False(t, sameCertificates("garbage", "garbage"))
	require.False(t, sameCertificates(ca1, ca1+"-----BEGIN CERTIFICATE-----\nMIIB\n"), "a truncated block is not ignored")
}
