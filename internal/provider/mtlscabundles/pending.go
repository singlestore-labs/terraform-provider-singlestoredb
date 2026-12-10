package mtlscabundles

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/singlestore-labs/singlestore-go/management"
)

// pendingUploadKey is the private-state key for an upload that Create saved
// unconfirmed. While it is in flight, GET answers 404 just as it does when
// nothing was uploaded, so Read and Delete treat absence as final only once
// the upload's grace period ends.
const pendingUploadKey = "pending_upload"

type pendingUpload struct {
	Deadline time.Time `json:"deadline"`
}

// privateState is the subset of the framework's private state API that the
// requests and responses share.
type privateState interface {
	GetKey(ctx context.Context, key string) ([]byte, diag.Diagnostics)
}

type privateStateWriter interface {
	SetKey(ctx context.Context, key string, value []byte) diag.Diagnostics
}

func setPendingUpload(ctx context.Context, w privateStateWriter, deadline time.Time) diag.Diagnostics {
	value, err := json.Marshal(pendingUpload{Deadline: deadline})
	if err != nil {
		var diags diag.Diagnostics
		diags.AddError("Failed to record the unconfirmed mTLS CA bundle upload", err.Error())

		return diags
	}

	return w.SetKey(ctx, pendingUploadKey, value)
}

func clearPendingUpload(ctx context.Context, w privateStateWriter) diag.Diagnostics {
	return w.SetKey(ctx, pendingUploadKey, nil)
}

// pendingUploadDeadline returns when an unconfirmed upload stops being
// expected to land, or the zero time if there is none.
func pendingUploadDeadline(ctx context.Context, p privateState) (time.Time, diag.Diagnostics) {
	value, diags := p.GetKey(ctx, pendingUploadKey)
	if diags.HasError() || len(value) == 0 {
		return time.Time{}, diags
	}

	var pending pendingUpload
	if err := json.Unmarshal(value, &pending); err != nil {
		diags.AddError("Failed to read the unconfirmed mTLS CA bundle upload", err.Error())

		return time.Time{}, diags
	}

	return pending.Deadline, diags
}

// inGrace reports whether an unconfirmed upload may still land.
func inGrace(deadline time.Time) bool {
	return !deadline.IsZero() && time.Now().Before(deadline)
}

// settled is the wait for an unconfirmed upload: done once anything is in
// place. Absence keeps polling, because it may be the upload in flight.
func settled(o observation) (outcome, error) {
	if out, err := stopOnAuth(o); err != nil {
		return out, err
	}

	if o.status == http.StatusOK && o.bundle != nil && !o.absent() {
		return succeeded, nil
	}

	return keepPolling, nil
}

// awaitPendingUpload waits until an unconfirmed upload is in place or its
// deadline passes. Absence is accepted only from a reading taken after the
// deadline; any other outcome is unknown, so an error is returned and the
// resource stays in state.
func (r *mtlsCABundleResource) awaitPendingUpload(ctx context.Context, id management.ClusterID, deadline time.Time) (observation, error) {
	var last observation
	err := poll(ctx, time.Until(deadline), r.observer(id), func(o observation) (outcome, error) {
		last = o

		return settled(o)
	})
	if err == nil || ctx.Err() != nil || errors.Is(err, errAuth) {
		return last, err
	}

	final, serr := r.read(ctx, id)
	if serr != nil {
		return final, fmt.Errorf("%w; a final read failed: %s", err, serr.Detail)
	}

	return final, nil
}

// readWithPending reads the bundle and the deadline of an unconfirmed upload.
func (r *mtlsCABundleResource) readWithPending(ctx context.Context, p privateState, id management.ClusterID) (observation, time.Time, diag.Diagnostics) {
	deadline, diags := pendingUploadDeadline(ctx, p)
	if diags.HasError() {
		return observation{}, deadline, diags
	}

	current, serr := r.read(ctx, id)
	if serr != nil {
		diags.AddError(serr.Summary, serr.Detail)
	}

	return current, deadline, diags
}

// settlePendingUpload waits for an unconfirmed upload when nothing is in
// place yet and it may still land. Otherwise it returns current unchanged.
func (r *mtlsCABundleResource) settlePendingUpload(ctx context.Context, id management.ClusterID, current observation, deadline time.Time) (observation, diag.Diagnostics) {
	var diags diag.Diagnostics
	if !current.absent() || !inGrace(deadline) {
		return current, diags
	}

	settledObs, err := r.awaitPendingUpload(ctx, id, deadline)
	if err != nil {
		diags.AddError(fmt.Sprintf("Failed to confirm whether the mTLS CA bundle upload to cluster %s landed", id),
			err.Error()+".\n\nTerraform kept the resource in state. Run the command again.")
	}

	return settledObs, diags
}
