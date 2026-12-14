package eth

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/account"
	"github.com/beatoz/beatoz-go/ctrlers/mocks/gov"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ctrlers/vm/evm"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

// A fixed-output precompile lets the HTTP and ABCI paths run with known EVM results.
type fixedCallOutput struct {
	data []byte
	err  error
}

func (*fixedCallOutput) RequiredGas([]byte) uint64      { return 100 }
func (out *fixedCallOutput) Run([]byte) ([]byte, error) { return out.data, out.err }

type callOutputQuery struct {
	*ethRPCFixture
	limits    *ctrlertypes.EthGasLimits
	govErr    xerrors.XError
	ctrler    *evm.EVMCtrler
	valueSize int
}

func (q *callOutputQuery) QuerySync(req abci.RequestQuery) (*abci.ResponseQuery, error) {
	if req.Path != "eth_call" && req.Path != "eth_estimateGas" {
		return q.ethRPCFixture.QuerySync(req)
	}
	q.queries = append(q.queries, req)
	value, err := q.ctrler.QueryEth(req, q.limits, q.govErr)
	q.valueSize = len(value)
	if err != nil {
		resp := &abci.ResponseQuery{Code: err.Code(), Log: err.Error()}
		if err == q.govErr {
			resp.Codespace = "gov_params"
		}
		return resp, nil
	}
	return &abci.ResponseQuery{Value: value}, nil
}

func TestEthCallOutputLimits(t *testing.T) {
	cfg := config.DefaultConfig("1")
	cfg.SetRoot(t.TempDir())
	cfg.App.QueryTimeout = time.Second
	logger := tmlog.NewNopLogger()
	accounts, err := account.NewAcctCtrler(cfg, logger)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, accounts.Close()) })
	to := common.HexToAddress("0x1234")
	acct := ctrlertypes.NewAccount(to.Bytes())
	acct.SetCode([]byte{1})
	require.NoError(t, accounts.SetAccount(acct, true))
	_, _, err = accounts.Commit()
	require.NoError(t, err)
	ctrler := evm.NewEVMCtrler(cfg, accounts, logger)
	t.Cleanup(func() { require.NoError(t, ctrler.Close()) })
	block := abci.RequestBeginBlock{Header: tmproto.Header{ChainID: cfg.ChainIdHex(), Height: 1, Time: time.Unix(1, 0)}}
	govHandler := gov.NewGovHandlerMock(ctrlertypes.DefaultGovParams())
	_, err = ctrler.BeginBlock(ctrlertypes.NewBlockContext(block, govHandler, accounts, ctrler, nil, nil, nil))
	require.NoError(t, err)
	_, height, err := ctrler.Commit()
	require.NoError(t, err)

	output := new(fixedCallOutput)
	require.NotContains(t, vm.PrecompiledContractsCancun, to)
	vm.PrecompiledContractsCancun[to] = output
	t.Cleanup(func() { delete(vm.PrecompiledContractsCancun, to) })
	handler, f := ethTestRPCHandler(t)
	f.baseHeight, f.blockHeight, f.appHeight = height, height, height
	f.blocks[height] = ethTestBlock(height)
	query := &callOutputQuery{ethRPCFixture: f, ctrler: ctrler, limits: &ctrlertypes.EthGasLimits{BlockGasLimit: 1_000_000, MinTrxGas: 5000}}
	f.env.ProxyAppQuery = query
	params := fmt.Sprintf(`[{"to":%q}]`, to)
	const revertLimit = 16384
	const revertMessage = "execution reverted: revert data exceeds 16384 bytes"

	output.err = vm.ErrExecutionReverted
	stringType, err := abi.NewType("string", "", nil)
	require.NoError(t, err)
	revertData := func(reason string) []byte {
		data, err := (abi.Arguments{{Type: stringType}}).Pack(reason)
		require.NoError(t, err)
		return append(common.FromHex("08c379a0"), data...)
	}
	reasonAtLimit := strings.Repeat("<", 1024)
	for _, tt := range []struct {
		data    []byte
		message string
	}{
		{revertData("not allowed"), "execution reverted: not allowed"},
		{revertData(reasonAtLimit), "execution reverted: " + reasonAtLimit},
		{revertData(reasonAtLimit + "<"), "execution reverted"},
		{common.FromHex("4e487b71" + strings.Repeat("00", 31) + "11"), "execution reverted: arithmetic underflow or overflow"},
		{common.FromHex("deadbeef"), "execution reverted"},
	} {
		output.data = tt.data
		for _, method := range []string{"eth_call", "eth_estimateGas"} {
			body := ethServerPost(t, handler, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, method, params))
			if tt.message == "execution reverted" {
				require.Less(t, len(body), 3<<10)
			}
			var resp ethServerTestResponse
			require.NoError(t, json.Unmarshal(body, &resp))
			ethRequireRawError(t, resp, 3, tt.message)
			require.Equal(t, `"`+hexutil.Encode(output.data)+`"`, string(resp.Error.Data))
		}
	}

	output.data = bytes.Repeat([]byte{0xab}, revertLimit)
	resp := ethServerRequest(t, handler, "eth_call", params)
	ethRequireRawError(t, resp, 3, "execution reverted")
	require.Equal(t, `"`+hexutil.Encode(output.data)+`"`, string(resp.Error.Data))

	output.data = append(output.data, 0xcd)
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		resp = ethServerRequest(t, handler, method, params)
		ethRequireRawError(t, resp, 3, revertMessage)
		require.Nil(t, resp.Error.Data)
		require.Less(t, query.valueSize, 256)
	}

	calls := make([]string, 100)
	for i := range calls {
		calls[i] = fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"eth_call","params":%s}`, i+1, params)
	}
	request := "[" + strings.Join(calls, ",") + "]"
	// Error(string) has a 4-byte selector, a 32-byte offset and a 32-byte length.
	longestReason := strings.Repeat("<", revertLimit-68)
	longestData := revertData(longestReason)[:revertLimit]
	decoded, err := abi.UnpackRevert(longestData)
	require.NoError(t, err)
	require.Equal(t, longestReason, decoded)
	paddedData := revertData(reasonAtLimit)
	paddedData = append(paddedData, make([]byte, revertLimit-len(paddedData))...)
	for _, tt := range []struct {
		name, message string
		data          []byte
		limit         int
	}{
		{"oversized", revertMessage, output.data, 16 << 10},
		{"longest decoded reason", "execution reverted", longestData, 4 << 20},
		{"longest echoed reason", "execution reverted: " + reasonAtLimit, paddedData, 4 << 20},
	} {
		output.data = tt.data
		body := ethServerPost(t, handler, request)
		t.Logf("100 reverts (%s): %d response body bytes", tt.name, len(body))
		require.Less(t, len(body), tt.limit)
		var batch []ethServerTestResponse
		require.NoError(t, json.Unmarshal(body, &batch))
		require.Len(t, batch, len(calls))
		for i, item := range batch {
			require.Equal(t, fmt.Sprint(i+1), string(item.ID))
			ethRequireRawError(t, item, 3, tt.message)
			if len(tt.data) > revertLimit {
				require.Nil(t, item.Error.Data)
			} else {
				require.Equal(t, `"`+hexutil.Encode(tt.data)+`"`, string(item.Error.Data))
			}
		}
	}

	shortError := strings.Repeat("é", 512)
	for _, tt := range []struct{ vmErr, message string }{
		{shortError, shortError},
		{shortError + "!", "evm error message exceeds 1024 bytes"},
		{revertMessage + "!", revertMessage + "!"},
		{revertMessage, revertMessage},
	} {
		output.err = errors.New(tt.vmErr)
		for _, method := range []string{"eth_call", "eth_estimateGas"} {
			resp := ethServerRequest(t, handler, method, params)
			ethRequireRawError(t, resp, -32000, tt.message)
			require.Nil(t, resp.Error.Data)
			if len(tt.vmErr) > 1024 {
				require.Less(t, query.valueSize, 256)
			}
		}
	}

	output.err = nil
	output.data = nil
	baseline := ethServerRequest(t, handler, "eth_estimateGas", params)
	require.Nil(t, baseline.Error)

	output.data = bytes.Repeat([]byte{0xab}, 1<<20)
	resp = ethServerRequest(t, handler, "eth_call", params)
	require.Nil(t, resp.Error)
	require.Equal(t, `"`+hexutil.Encode(output.data)+`"`, string(resp.Result))

	output.data = append(output.data, 0xcd)
	resp = ethServerRequest(t, handler, "eth_estimateGas", params)
	require.Nil(t, resp.Error)
	require.Equal(t, baseline.Result, resp.Result)
	require.Less(t, query.valueSize, 256)
	resp = ethServerRequest(t, handler, "eth_call", params)
	ethRequireRawError(t, resp, -32000, "return data exceeds 1048576 bytes")
	require.Nil(t, resp.Error.Data)
	require.Less(t, query.valueSize, 256)
}
