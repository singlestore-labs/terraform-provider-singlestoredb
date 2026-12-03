package mtlscabundles

import (
	"context"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
)

// Both arguments force replacement, and replacing the bundle interrupts mTLS
// logins for the whole workspace group. keepEquivalentState keeps the stored
// value in the plan when the configured one is equivalent, so RequiresReplace,
// which must come after it, sees no change. Read keeps the stored values for
// the same reason (see refreshedModel).
type keepEquivalentState struct {
	description string
	equivalent  func(a, b string) bool
}

var _ planmodifier.String = keepEquivalentState{}

func (m keepEquivalentState) Description(_ context.Context) string {
	return m.description
}

func (m keepEquivalentState) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (m keepEquivalentState) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() || req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}

	if m.equivalent(req.StateValue.ValueString(), req.ConfigValue.ValueString()) {
		resp.PlanValue = req.StateValue
	}
}

// sameUUID reports whether a and b spell the same UUID. The UUID validator
// accepts any spelling uuid.Parse does: uppercase, no dashes, URN.
func sameUUID(a, b string) bool {
	ua, aErr := uuid.Parse(a)
	ub, bErr := uuid.Parse(b)

	return aErr == nil && bErr == nil && ua == ub
}

func keepSameUUID() planmodifier.String {
	return keepEquivalentState{
		description: "Keeps the stored value when the configured value spells the same UUID.",
		equivalent:  sameUUID,
	}
}

func keepSameCertificates() planmodifier.String {
	return keepEquivalentState{
		description: "Keeps the stored value when the configured bundle holds the same certificates.",
		equivalent:  sameCertificates,
	}
}
