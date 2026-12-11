package mtlscabundles

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

const (
	pemCertificateType = "CERTIFICATE"
	pemBeginPrefix     = "-----BEGIN "
)

var errEmptyBundle = errors.New("the CA bundle is empty")

// validateBundle mirrors the checks POST /v2/clusters/{clusterID}/caBundle
// applies synchronously, so a bad bundle fails at plan instead of at apply.
// It is stricter in one way: the API stores PEM blocks other than certificates,
// including private keys, so those are rejected here. Text between or after the
// blocks is allowed because CA bundle files often carry comment lines.
func validateBundle(bundle string) error {
	if bundle == "" {
		return errEmptyBundle
	}

	for i, r := range bundle {
		if r > unicode.MaxASCII {
			return fmt.Errorf("the CA bundle must contain only ASCII characters; found %q at byte %d", r, i)
		}
	}

	// The API rejects a bundle that does not start with a certificate block,
	// including one with a leading blank line.
	if !strings.HasPrefix(bundle, pemBeginPrefix+pemCertificateType+"-----") {
		return errors.New("the CA bundle must start with -----BEGIN CERTIFICATE-----, without leading whitespace")
	}

	// The prefix check guarantees a BEGIN line, so a bundle without a
	// decodable certificate fails in parseCertificates.
	_, err := parseCertificates(bundle)

	return err
}

// parseCertificates decodes every PEM block in bundle and returns the DER bytes
// of each certificate. A block of any other type, a certificate that does not
// parse, or a block that does not decode is an error.
func parseCertificates(bundle string) ([][]byte, error) {
	var ders [][]byte

	// pem.Decode skips a block it cannot decode, such as a truncated one or
	// one with invalid base64, and moves on to the next. Count the BEGIN
	// lines so a skipped block is reported instead of ignored.
	begins := strings.Count(bundle, pemBeginPrefix)

	rest := []byte(bundle)
	for n := 1; ; n++ {
		var block *pem.Block

		block, rest = pem.Decode(rest)
		if block == nil {
			if decoded := n - 1; decoded < begins {
				return nil, fmt.Errorf("%d of %d PEM blocks could not be decoded; check for a truncated block or invalid base64", begins-decoded, begins)
			}

			return ders, nil
		}

		if block.Type != pemCertificateType {
			return nil, fmt.Errorf("PEM block %d is %q; a CA bundle must contain only %s blocks", n, block.Type, pemCertificateType)
		}

		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, fmt.Errorf("PEM block %d is not a valid certificate: %w", n, err)
		}

		ders = append(ders, block.Bytes)
	}
}

// sameCertificates reports whether a and b hold the same certificates in the
// same order, ignoring whitespace, line endings, and text outside PEM blocks.
func sameCertificates(a, b string) bool {
	aCerts, aErr := parseCertificates(a)
	bCerts, bErr := parseCertificates(b)
	if aErr != nil || bErr != nil || len(aCerts) == 0 || len(aCerts) != len(bCerts) {
		return false
	}

	for i := range aCerts {
		if !bytes.Equal(aCerts[i], bCerts[i]) {
			return false
		}
	}

	return true
}

var _ validator.String = bundleValidator{}

type bundleValidator struct{}

func (bundleValidator) Description(_ context.Context) string {
	return "value must be a PEM-encoded CA bundle that contains only certificates"
}

func (v bundleValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (bundleValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	if err := validateBundle(req.ConfigValue.ValueString()); err != nil {
		resp.Diagnostics.AddAttributeError(req.Path, "Invalid CA bundle", err.Error())
	}
}
