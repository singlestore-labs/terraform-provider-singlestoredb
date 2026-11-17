package util

import (
	"context"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// UnreportedCIDR is the range the platform adds to every workspace group
// firewall for its own internal traffic. Management API strips this exact string
// when it reports firewall ranges, so a user's 10.0.0.0/8 is enforced but never
// reported back, and an allowlist left empty by the strip is reported as
// allowAllTraffic. The provider would wait for the range until the timeout, and
// refresh would store an allowlist the deployment does not have. Other spellings
// of the same network, such as 10.1.2.3/8, are not stripped.
const UnreportedCIDR = "10.0.0.0/8"

var _ validator.String = firewallRangeValidator{}

type firewallRangeValidator struct{}

func (v firewallRangeValidator) Description(_ context.Context) string {
	return "must not be " + UnreportedCIDR + "; use 10.0.0.0/9 and 10.128.0.0/9 instead"
}

func (v firewallRangeValidator) MarkdownDescription(ctx context.Context) string {
	return v.Description(ctx)
}

func (v firewallRangeValidator) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || req.ConfigValue.ValueString() != UnreportedCIDR {
		return
	}

	resp.Diagnostics.AddAttributeError(req.Path, "Unsupported firewall range",
		"SingleStore reserves "+UnreportedCIDR+" for internal traffic and leaves it out of the firewall ranges it reports, so Terraform cannot confirm it was applied: "+
			"the apply waits until it times out, and refresh reports a different allowlist. "+
			"Use the two ranges \"10.0.0.0/9\" and \"10.128.0.0/9\", which cover the same addresses.")
}

// NewFirewallRangeValidator rejects firewall ranges the Management API does not
// report back. Null and unknown values are skipped; unknown ranges are checked
// again when they become known.
func NewFirewallRangeValidator() validator.String {
	return firewallRangeValidator{}
}
