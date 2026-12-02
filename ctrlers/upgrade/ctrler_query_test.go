package upgrade

import (
	"testing"

	"github.com/beatoz/beatoz-go/ctrlers/mocks"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func Test_Query(t *testing.T) {
	ctrler := initLedger(t)
	reserveTestPlan(t, ctrler, "v2", 4)
	require.NoError(t, mocks.DoAllProcess(ctrler))
	ctrler.SetMigration("v2", nil)
	require.NoError(t, mocks.DoAllProcess(ctrler))

	for _, test := range []struct {
		name   string
		path   string
		height int64
		data   string
		errMsg string
		result string
	}{
		{name: "reserved_none", path: "upgrade_reserved", height: 1, result: `null`},
		{name: "reserved", path: "upgrade_reserved", height: 3, result: `{"name":"v2","height":"4","info":"info-v2","proposalTxHash":"0102"}`},
		{name: "reserved_after_upgrade", path: "upgrade_reserved", height: 4, result: `null`},
		{name: "completed_none", path: "upgrade_completed", height: 3, result: `[]`},
		{name: "completed_all", path: "upgrade_completed", height: 4, result: `[{"name":"v2","height":"4"}]`},
		{name: "completed_by_name", path: "upgrade_completed", height: 4, data: "v2", result: `{"name":"v2","height":"4"}`},
		{name: "completed_unknown_name", path: "upgrade_completed", height: 4, data: "v3", errMsg: xerrors.ErrNotFoundResult.Error()},
		{name: "unknown_path", path: "upgrade_unknown", height: 4, errMsg: "unknown query path"},
		{name: "uncommitted_height", path: "upgrade_reserved", height: 100, errMsg: xerrors.ErrQuery.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			bz, xerr := ctrler.Query(abcitypes.RequestQuery{Path: test.path, Height: test.height, Data: []byte(test.data)})
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				require.True(t, xerr.Contains(xerrors.ErrQuery))
				return
			}
			require.NoError(t, xerr)
			require.JSONEq(t, test.result, string(bz))
		})
	}
}
