package util_test

import (
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/singlestore-labs/terraform-provider-singlestoredb/internal/provider/util"
	"github.com/stretchr/testify/require"
)

func TestFirewallRangeValidator(t *testing.T) {
	for name, tc := range map[string]struct {
		value   types.String
		wantErr bool
	}{
		"null":                     {value: types.StringNull()},
		"unknown":                  {value: types.StringUnknown()},
		"unreported range":         {value: types.StringValue("10.0.0.0/8"), wantErr: true},
		"same network, other form": {value: types.StringValue("10.1.2.3/8")},
		"narrower range":           {value: types.StringValue("10.0.0.0/9")},
		"unrestricted":             {value: types.StringValue("0.0.0.0/0")},
	} {
		t.Run(name, func(t *testing.T) {
			resp := &validator.StringResponse{}
			util.NewFirewallRangeValidator().ValidateString(t.Context(), validator.StringRequest{ConfigValue: tc.value}, resp)
			require.Equal(t, tc.wantErr, resp.Diagnostics.HasError(), resp.Diagnostics)
		})
	}
}
