package types

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpgradePlanOptionValidateBasic(t *testing.T) {
	for _, test := range []struct {
		name   string
		opt    UpgradePlanOption
		errMsg string
	}{
		{name: "valid", opt: UpgradePlanOption{Name: "v2.0_rc-1", Height: 1, Info: strings.Repeat("a", MaxUpgradeInfoLength)}},
		{name: "max_name_length", opt: UpgradePlanOption{Name: strings.Repeat("a", MaxUpgradeNameLength), Height: 1}},
		{name: "empty_name", opt: UpgradePlanOption{Name: "", Height: 1}, errMsg: "upgrade name is empty"},
		{name: "too_long_name", opt: UpgradePlanOption{Name: strings.Repeat("a", MaxUpgradeNameLength+1), Height: 1}, errMsg: "upgrade name is too long"},
		{name: "dot_name", opt: UpgradePlanOption{Name: ".", Height: 1}, errMsg: "invalid upgrade name"},
		{name: "dot_dot_name", opt: UpgradePlanOption{Name: "..", Height: 1}, errMsg: "invalid upgrade name"},
		{name: "space_in_name", opt: UpgradePlanOption{Name: "v 2", Height: 1}, errMsg: "invalid character in upgrade name"},
		{name: "slash_in_name", opt: UpgradePlanOption{Name: "v/2", Height: 1}, errMsg: "invalid character in upgrade name"},
		{name: "zero_height", opt: UpgradePlanOption{Name: "v2", Height: 0}, errMsg: "invalid upgrade height"},
		{name: "negative_height", opt: UpgradePlanOption{Name: "v2", Height: -1}, errMsg: "invalid upgrade height"},
		{name: "too_long_info", opt: UpgradePlanOption{Name: "v2", Height: 1, Info: strings.Repeat("a", MaxUpgradeInfoLength+1)}, errMsg: "upgrade info is too long"},
	} {
		t.Run(test.name, func(t *testing.T) {
			xerr := test.opt.ValidateBasic()
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				return
			}
			require.NoError(t, xerr)
		})
	}
}
