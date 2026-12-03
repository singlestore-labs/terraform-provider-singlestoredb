package mtlscabundles

import (
	"context"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"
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

// replaceIfPending plans a replacement while the upload is unconfirmed
// (PENDING). Read keeps such a resource, with the intended bundle, while
// nothing is in place, so Delete can remove a late upload before the new one.
// Terraform honors RequiresReplace only for a changed value, so the planned
// state becomes unknown. Otherwise it keeps the stored value: every argument
// forces replacement, and a replacement is planned as a create without prior
// state, so a stale value cannot leak, while keepEquivalentState keeping an
// equivalent argument would otherwise plan an update with nothing to do.
type replaceIfPending struct{}

var _ planmodifier.String = replaceIfPending{}

func (replaceIfPending) Description(_ context.Context) string {
	return "Requires replacement while the upload is unconfirmed; otherwise keeps the stored value."
}

func (m replaceIfPending) MarkdownDescription(ctx context.Context) string {
	return m.Description(ctx)
}

func (replaceIfPending) PlanModifyString(_ context.Context, req planmodifier.StringRequest, resp *planmodifier.StringResponse) {
	if req.StateValue.IsNull() || req.StateValue.IsUnknown() {
		return
	}

	if req.StateValue.ValueString() == statePending {
		resp.PlanValue = types.StringUnknown()
		resp.RequiresReplace = true

		return
	}

	if req.PlanValue.IsUnknown() {
		resp.PlanValue = req.StateValue
	}
}
