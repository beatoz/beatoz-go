package eth

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/big"
	"strings"
	"testing"
	"time"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
)

func TestEthServerCallData(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	fixture.callResult = ctrlertypes.VMCallResult{UsedGas: 21000, ReturnData: []byte{0xde, 0xad, 0xbe, 0xef}}
	from := "0x" + strings.Repeat("ab", 20)
	to := "0x" + strings.Repeat("cd", 20)
	fixture.accounts[string(common.HexToAddress(to).Bytes())] = []byte(`{"code":"00"}`)
	contractHeader := make([]byte, 80)
	copy(contractHeader[20:40], common.HexToAddress(to).Bytes())
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		t.Run(method, func(t *testing.T) {
			for _, tt := range []struct {
				args string
				want []byte
			}{
				{fmt.Sprintf(`{"to":%q}`, to), contractHeader},
				{fmt.Sprintf(`{"to":%q,"data":"0x"}`, to), contractHeader},
				{fmt.Sprintf(`{"to":%q,"data":"","input":"0X"}`, to), contractHeader},
				{`{"data":"0xAB","input":"0Xab"}`, append(make([]byte, 80), 0xab)},
				{fmt.Sprintf(`{"to":%q,"value":"","gas":"","gasPrice":"","maxFeePerGas":"","maxPriorityFeePerGas":""}`, to), contractHeader},
				{`{"value":"0X1","gas":"0X5208","input":"0xaa","gasPrice":"0X3","maxFeePerGas":"0X4","maxPriorityFeePerGas":"0X5"}`, append(append(make([]byte, 71), 1), 0, 0, 0, 0, 0, 0, 0x52, 8, 0xaa)},
				{`{"from":null,"to":null,"gas":null,"value":null,"data":null,"input":"0x00","unknown":{"anything":true}}`, make([]byte, 81)},
				{fmt.Sprintf(`{"from":%q,"to":%q,"data":"0x00"}`, "0X"+strings.Repeat("aB", 20), "0X"+strings.Repeat("Cd", 20)), append(append(bytes.Repeat([]byte{0xab}, 20), bytes.Repeat([]byte{0xcd}, 20)...), make([]byte, 41)...)},
				{fmt.Sprintf(`{"to":%q,"gas":"0x0"}`, to), contractHeader},
				{fmt.Sprintf(`{"to":%q,"blockGasLimit":"0xffffffffffffffff"}`, to), contractHeader},
				{`{"gas":"0x102030405060708","input":"0xaabb"}`, append(make([]byte, 72), 1, 2, 3, 4, 5, 6, 7, 8, 0xaa, 0xbb)},
				{`{"gas":"0xffffffffffffffff","input":"0x00"}`, append(append(make([]byte, 72), bytes.Repeat([]byte{0xff}, 8)...), 0)},
				{`{"input":"0x1234"}`, append(make([]byte, 80), 0x12, 0x34)},
				{`{"data":"0x1234"}`, append(make([]byte, 80), 0x12, 0x34)},
				{`{"data":"0x1234","input":"0x1234"}`, append(make([]byte, 80), 0x12, 0x34)},
				{
					fmt.Sprintf(`{"from":%q,"to":%q,"value":"0x102","input":"0xaAbB","gas":"0x0","gasPrice":"0x1","maxFeePerGas":"0xff","maxPriorityFeePerGas":"0x2"}`, from, to),
					append(append(append(bytes.Repeat([]byte{0xab}, 20), bytes.Repeat([]byte{0xcd}, 20)...), append(big.NewInt(258).FillBytes(make([]byte, 32)), make([]byte, 8)...)...), 0xaa, 0xbb),
				},
				{`{"value":"0x` + strings.Repeat("f", 64) + `","input":"0x00"}`, append(append(make([]byte, 40), bytes.Repeat([]byte{0xff}, 32)...), make([]byte, 9)...)},
			} {
				fixture.queries = nil
				response := ethServerRequest(t, handler, method, `[`+tt.args+`]`)
				require.Nil(t, response.Error, tt.args)
				want := `"0xdeadbeef"`
				if method == "eth_estimateGas" {
					want = `"0x5208"`
				}
				require.JSONEq(t, want, string(response.Result))
				require.Equal(t, "block_height", fixture.queries[0].Path)
				query := fixture.queries[len(fixture.queries)-1]
				require.Equal(t, method, query.Path)
				require.Equal(t, fixture.appHeight, query.Height)
				wantData := make([]byte, 108)
				copy(wantData, tt.want[:80])
				header := fixture.blocks[fixture.appHeight].Block.Header
				binary.BigEndian.PutUint64(wantData[80:88], uint64(header.Time.Unix()))
				copy(wantData[88:108], header.ProposerAddress)
				require.Equal(t, append(wantData, tt.want[80:]...), query.Data)
			}
		})
	}
	fixture.callResult.ReturnData = nil
	response := ethServerRequest(t, handler, "eth_call", `[{"input":"0x00"}]`)
	require.Nil(t, response.Error)
	require.JSONEq(t, `"0x"`, string(response.Result))
}

func TestEthServerCallBlockContext(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	for height, block := range fixture.blocks {
		block.Block.Time = time.Unix(1_700_000_000+height, 123456789).UTC()
		block.Block.ProposerAddress = bytes.Repeat([]byte{byte(height)}, 20)
	}
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		for _, tt := range []struct {
			selector string
			height   int64
		}{
			{"", 11}, {`,null`, 11}, {`,"latest"`, 11}, {`,"pending"`, 11}, {`,"safe"`, 11}, {`,"finalized"`, 11},
			{`,"0xb"`, 11}, {`,"earliest"`, 10}, {`,{"blockNumber":"earliest"}`, 10},
			{fmt.Sprintf(`,{"blockHash":%q}`, hexutil.Encode(fixture.blocks[10].BlockID.Hash)), 10},
		} {
			// The block store is ahead of the committed app state.
			fixture.appHeight = 11
			block := ethServerRequest(t, handler, "eth_getBlockByNumber", fmt.Sprintf(`[%q]`, hexutil.EncodeUint64(uint64(tt.height))))
			require.Nil(t, block.Error)
			header := ethTestBlockFields(t, block.Result)
			fixture.queries = nil
			fixture.blockReads = nil
			response := ethServerRequest(t, handler, method, `[{"from":"0x`+strings.Repeat("ff", 20)+`","input":"0xaabb"}`+tt.selector+`]`)
			require.Nil(t, response.Error, tt.selector)
			require.Empty(t, fixture.blockReads, tt.selector)
			require.Equal(t, "block_height", fixture.queries[0].Path)
			query := fixture.queries[len(fixture.queries)-1]
			require.Equal(t, method, query.Path)
			require.Equal(t, tt.height, query.Height)
			require.False(t, query.Prove)
			require.Len(t, query.Data, 110)
			wantTime := uint64(1_700_000_000 + tt.height)
			wantMiner := bytes.Repeat([]byte{byte(tt.height)}, 20)
			require.Equal(t, fmt.Sprintf(`"0x%x"`, wantTime), string(header["timestamp"]))
			require.Equal(t, fmt.Sprintf(`"0x%x"`, wantMiner), string(header["miner"]))
			require.Equal(t, wantTime, binary.BigEndian.Uint64(query.Data[80:88]))
			require.Equal(t, wantMiner, query.Data[88:108])
			require.Equal(t, []byte{0xaa, 0xbb}, query.Data[108:])
		}
	}
	// Match the block formatter's padding and truncation as well as normal addresses.
	for _, tt := range []struct{ proposer, want []byte }{
		{nil, make([]byte, 20)},
		{[]byte{0xab, 0xcd}, append(make([]byte, 18), 0xab, 0xcd)},
		{bytes.Repeat([]byte{0xef}, 22), bytes.Repeat([]byte{0xef}, 20)},
	} {
		fixture.blocks[11].Block.ProposerAddress = tt.proposer
		response := ethServerRequest(t, handler, "eth_call", `[{"input":"0x00"},"latest"]`)
		require.Nil(t, response.Error)
		query := fixture.queries[len(fixture.queries)-1]
		require.Equal(t, tt.want, query.Data[88:108])
	}
}

func TestEthServerCallGovernanceError(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	fixture.codespace = "gov_params"
	fixture.queryLog = "fixture query"
	for _, tt := range []struct {
		tag    string
		height int64
	}{
		{"latest", 12}, {"0xa", 10}, {"0xb", 11},
	} {
		t.Run(tt.tag, func(t *testing.T) {
			fixture.queryCode = xerrors.ErrCodeQuery
			want := fmt.Sprintf("gov_params at height %d: fixture query (code %d)", tt.height, fixture.queryCode)
			for _, path := range []string{"eth_call", "eth_estimateGas"} {
				resp := ethServerRequest(t, handler, path, fmt.Sprintf(`[{"input":"0x00"},%q]`, tt.tag))
				ethRequireRawError(t, resp, -32000, want)
			}
			fixture.codePath = "gov_params"
			params := fmt.Sprintf(`[{"to":"0x0000000000000000000000000000000000001234"},%q]`, tt.tag)
			resp := ethServerRequest(t, handler, "eth_estimateGas", params)
			ethRequireRawError(t, resp, -32000, want)
			fixture.codePath = ""
		})
	}
	fixture.govValues = map[int64][]byte{12: []byte(`{"blockGasLimit":"0","gasPrice":"1","minTrxGas":"5000"}`)}
	fixture.queryCode = xerrors.ErrCodeOrdinary
	for _, path := range []string{"eth_call", "eth_estimateGas"} {
		fixture.codePath = path
		resp := ethServerRequest(t, handler, path, `[{"input":"0x00"}]`)
		ethRequireRawError(t, resp, -32000, "gov_params gas values must be non-negative decimal strings")
	}
	fixture.codePath = ""
	fixture.codespace = ""
	fixture.queryCode = xerrors.ErrCodeQuery
	fixture.queryLog = "account snapshot unavailable"
	args := `[{"to":"0x0000000000000000000000000000000000001234"},"0xa"]`
	resp := ethServerRequest(t, handler, "eth_estimateGas", args)
	ethRequireRawError(t, resp, -32000, fmt.Sprintf("gov_params at height 10: fixture query (code %d)", fixture.queryCode))
	fixture.codePath = "account"
	resp = ethServerRequest(t, handler, "eth_estimateGas", args)
	ethRequireRawError(t, resp, -32000, fixture.queryLog)
}

func TestEthServerCallHeaderNotFound(t *testing.T) {
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		for _, tt := range []struct {
			name, selector string
			appHeight      int64
			missingHeight  int64
		}{
			{"missing_number", `,"0xb"`, 12, 11},
			{"missing_latest", `,"latest"`, 12, 12},
			{"below_store_base", `,"0x9"`, 12, 0},
			{"above_store_height", `,"latest"`, 13, 0},
			{"no_committed_block", `,"latest"`, 0, 0},
		} {
			t.Run(method+"/"+tt.name, func(t *testing.T) {
				handler, fixture := ethTestRPCHandler(t)
				fixture.appHeight = tt.appHeight
				delete(fixture.blocks, tt.missingHeight)
				response := ethServerRequest(t, handler, method, `[{"input":"0x00"} `+tt.selector+`]`)
				require.NotNil(t, response.Error)
				require.Equal(t, -32000, response.Error.Code)
				require.Equal(t, "header not found", response.Error.Message)
				require.Empty(t, fixture.blockReads)
				require.Len(t, fixture.queries, 1)
				require.Equal(t, "block_height", fixture.queries[0].Path)
			})
		}
	}
}

func TestEthServerCallInvalidParams(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	invalid := []string{
		`{"from":"0x1"}`, `{"to":"bad"}`, `{"data":"0x1"}`, `{"input":"0xgg"}`,
		`{"gas":"0x01","gas":"0x1"}`, `{"from":"0x1","from":null}`, `{"data":"0x1","data":"0x12"}`,
		`{"data":"0x12","input":"0x34"}`, `{"data":"aa"}`, `{"data":"0x+1"}`, `{"data":"0x 1"}`, `{"data":1}`, `{"value":1}`, `{"gas":21000}`, `{"gas":"0x10000000000000000"}`,
	}
	for _, field := range []string{"value", "gas", "gasPrice", "maxFeePerGas", "maxPriorityFeePerGas"} {
		for _, quantity := range []string{"1", "0x", "0x00", "0x01", "-1", "0x+1", "0x-1", "0x1_0", "0xgg", "0x 1", "0x1" + strings.Repeat("0", 64)} {
			invalid = append(invalid, fmt.Sprintf(`{%q:%q}`, field, quantity))
		}
	}
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		for _, args := range invalid {
			fixture.queries = nil
			response := ethServerRequest(t, handler, method, `[`+args+`]`)
			require.NotNil(t, response.Error, args)
			require.Equal(t, -32602, response.Error.Code, args)
			require.Empty(t, fixture.queries)
			if args == `{"data":"0x12","input":"0x34"}` {
				require.Equal(t, `both "data" and "input" are set and not equal`, response.Error.Message)
			}
		}
	}
}

func TestEthUnsupportedRecipients(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		for _, tc := range []struct{ args, message string }{
			{`{}`, "contract creation with empty data is not supported"},
			{`{"to":null,"data":"0x","input":"0x"}`, "contract creation with empty data is not supported"},
			{`{"to":"0x0000000000000000000000000000000000000000","input":"0x00"}`, "sending data to the zero address is not supported"},
		} {
			response := ethServerRequest(t, handler, method, `[`+tc.args+`]`)
			ethRequireRawError(t, response, -32000, tc.message)
			require.Empty(t, f.queries)
		}
	}
}

func TestEthEstimateDataWithoutCode(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	to := common.HexToAddress("0x1234")
	params := fmt.Sprintf(`[{"to":%q,"data":"0x00"},"0xa"]`, to)
	response := ethServerRequest(t, handler, "eth_estimateGas", params)
	ethRequireRawError(t, response, -32000, "invalid account type")
	require.Equal(t, []abci.RequestQuery{{Path: "block_height"}, {Path: "account", Data: to.Bytes(), Height: 10}}, f.queries)
	response = ethServerRequest(t, handler, "eth_call", params)
	require.Nil(t, response.Error)
	require.JSONEq(t, `"0x"`, string(response.Result))
}

func TestEthServerCallExecutionErrors(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	stringType, err := abi.NewType("string", "", nil)
	require.NoError(t, err)
	reasonData, err := (abi.Arguments{{Type: stringType}}).Pack("not allowed")
	require.NoError(t, err)
	revertData := append([]byte{0x08, 0xc3, 0x79, 0xa0}, reasonData...)
	for _, method := range []string{"eth_call", "eth_estimateGas"} {
		for _, tt := range []struct {
			vmErr, message string
			data           []byte
			code           int
		}{
			{"execution reverted", "execution reverted: not allowed", revertData, 3},
			{"execution reverted", "execution reverted", nil, 3},
			{"execution reverted", "execution reverted", []byte{0xde, 0xad}, 3},
			{"out of gas", "out of gas", nil, -32000},
			{"gas required exceeds allowance (21064)", "gas required exceeds allowance (21064)", nil, -32000},
			{"invalid opcode: INVALID", "invalid opcode: INVALID", nil, -32000},
			{"insufficient balance for transfer", "insufficient balance for transfer", nil, -32000},
		} {
			fixture.callResult = ctrlertypes.VMCallResult{UsedGas: 21000, Err: tt.vmErr, ReturnData: tt.data}
			response := ethServerRequest(t, handler, method, `[{"input":"0x00"}]`)
			require.NotNil(t, response.Error)
			require.Equal(t, tt.code, response.Error.Code)
			require.Equal(t, tt.message, response.Error.Message)
			require.Empty(t, response.Result)
			if tt.code == 3 {
				require.JSONEq(t, fmt.Sprintf("%q", hexutil.Encode(tt.data)), string(response.Error.Data))
			} else {
				require.Empty(t, response.Error.Data)
			}
		}
		fixture.callValue = []byte(`{"usedGas":`)
		response := ethServerRequest(t, handler, method, `[{"input":"0x00"}]`)
		require.NotNil(t, response.Error)
		require.Equal(t, -32000, response.Error.Code)
		fixture.callValue = nil
	}
	fixture.callResult = ctrlertypes.VMCallResult{UsedGas: -1}
	response := ethServerRequest(t, handler, "eth_estimateGas", `[{"input":"0x00"}]`)
	require.NotNil(t, response.Error)
	require.Equal(t, -32000, response.Error.Code)
}

func TestEthEstimateTransferPaths(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.govValues = map[int64][]byte{
		10: []byte(`{"blockGasLimit":"120000000","gasPrice":"1","minTrxGas":"5000"}`),
		11: []byte(`{"blockGasLimit":"120000000","gasPrice":"1","minTrxGas":"7000"}`),
	}
	f.appHeight = 11
	f.callResult = ctrlertypes.VMCallResult{UsedGas: 21000, ReturnData: []byte{0xab}}
	to := common.HexToAddress("0x1234")
	contract := common.HexToAddress("0xabcd")
	f.accounts[string(contract.Bytes())] = []byte(`{"balance":"0","code":"00"}`)

	for _, tc := range []struct {
		name, args, tag, estimate string
		height                    int64
		receiver                  *common.Address
		evm                       bool
	}{
		{"ordinary", fmt.Sprintf(`{"to":%q}`, to), "earliest", "0x1388", 10, &to, false},
		{"empty data and input", fmt.Sprintf(`{"to":%q,"data":"0x","input":"0x"}`, to), "pending", "0x1b58", 11, &to, false},
		{"zero", `{"to":"0x0000000000000000000000000000000000000000"}`, "latest", "0x1b58", 11, &common.Address{}, false},
		{"precompile", `{"to":"0x0000000000000000000000000000000000000001","input":"0x"}`, "0xa", "0x1388", 10, &common.Address{19: 1}, false},
		{"receiver has code", fmt.Sprintf(`{"to":%q,"data":"0x"}`, contract), "0xa", "0x5208", 10, &contract, true},
		{"data", fmt.Sprintf(`{"to":%q,"data":"0x00"}`, contract), "0xb", "0x5208", 11, &contract, true},
		{"input", fmt.Sprintf(`{"to":%q,"input":"0x01"}`, contract), "0xb", "0x5208", 11, &contract, true},
		{"creation", `{"input":"0x00"}`, "0xa", "0x5208", 10, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, method := range []string{"eth_estimateGas", "eth_call"} {
				f.queries = nil
				resp := ethServerRequest(t, handler, method, fmt.Sprintf(`[%s,%q]`, tc.args, tc.tag))
				require.Nil(t, resp.Error)
				queries := []abci.RequestQuery{{Path: "block_height"}}
				if method == "eth_estimateGas" && tc.receiver != nil {
					queries = append(queries, abci.RequestQuery{Path: "account", Data: tc.receiver.Bytes(), Height: tc.height})
				}
				if method == "eth_estimateGas" {
					queries = append(queries, abci.RequestQuery{Path: "gov_params", Height: tc.height})
				}
				want := tc.estimate
				if method == "eth_call" {
					want = "0xab"
				}
				require.JSONEq(t, fmt.Sprintf("%q", want), string(resp.Result))
				if method == "eth_call" || tc.evm {
					require.Len(t, f.queries, len(queries)+1)
					vmQuery := f.queries[len(queries)]
					require.Equal(t, method, vmQuery.Path)
					require.Equal(t, tc.height, vmQuery.Height)
				} else {
					require.Len(t, f.queries, len(queries))
				}
				require.Equal(t, queries, f.queries[:len(queries)])
			}
		})
	}
}

func TestEthEstimateEVMMinimum(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.govValues = map[int64][]byte{11: []byte(`{"blockGasLimit":"120000000","gasPrice":"1","minTrxGas":"40000"}`)}
	f.callResult.UsedGas = 21_100
	to := common.HexToAddress("0x1234")
	f.accounts[string(to.Bytes())] = []byte(`{"code":"00"}`)
	for _, recipient := range []string{"", fmt.Sprintf(`"to":%q,`, to)} {
		for _, tc := range []struct{ height, gas, want string }{
			{"0xa", "0x0", "0x526c"},
			{"0xb", "0x0", "0x9c40"},
			{"0xb", "0x9c40", "0x9c40"},
			{"0xb", "0x9c3f", ""},
		} {
			params := fmt.Sprintf(`[{%s"input":"0x00","gas":%q},%q]`, recipient, tc.gas, tc.height)
			resp := ethServerRequest(t, handler, "eth_estimateGas", params)
			if tc.want == "" {
				ethRequireRawError(t, resp, -32000, "gas required exceeds allowance (39999)")
			} else {
				require.Nil(t, resp.Error)
				require.JSONEq(t, fmt.Sprintf("%q", tc.want), string(resp.Result))
			}
		}
	}
}

func TestEthEstimateNativeTransferLimits(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.govValues = map[int64][]byte{10: []byte(`{"blockGasLimit":"120000000","gasPrice":"1","minTrxGas":"7000"}`)}
	from := common.HexToAddress("0xabcd")
	to := common.HexToAddress("0x1234")
	f.accounts[string(from.Bytes())] = []byte(`{"balance":"10"}`)
	for _, tc := range []struct {
		name, args, message string
		sender              *common.Address
	}{
		{"excess value", fmt.Sprintf(`"from":%q,"value":"0xb"`, from), "insufficient funds for gas * price + value: address " + from.Hex() + " have 10 want 11", &from},
		{"exact balance ignores fees", fmt.Sprintf(`"from":%q,"value":"0xa","gasPrice":"0xffff"`, from), "", &from},
		{"omitted sender", `"value":"0x0"`, "", nil},
		{"omitted sender with value", `"value":"0x1"`, "insufficient funds for gas * price + value: address " + (common.Address{}).Hex() + " have 0 want 1", &common.Address{}},
		{"self transfer", fmt.Sprintf(`"from":%q,"value":"0x1"`, to), "insufficient funds for gas * price + value: address " + to.Hex() + " have 0 want 1", nil},
		{"below minimum", `"gas":"0x1b57"`, "gas required exceeds allowance (6999)", nil},
		{"explicit zero", `"gas":"0x0"`, "", nil},
		{"one", `"gas":"0x1"`, "gas required exceeds allowance (1)", nil},
		{"exact minimum", `"gas":"0x1b58"`, "", nil},
		{"above minimum", `"gas":"0xc350"`, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.queries = nil
			resp := ethServerRequest(t, handler, "eth_estimateGas", fmt.Sprintf(`[{"to":%q,%s},"0xa"]`, to, tc.args))
			if tc.message != "" {
				ethRequireRawError(t, resp, -32000, tc.message)
			} else {
				require.Nil(t, resp.Error)
				require.JSONEq(t, `"0x1b58"`, string(resp.Result))
			}
			queries := []abci.RequestQuery{{Path: "block_height"}, {Path: "account", Data: to.Bytes(), Height: 10}, {Path: "gov_params", Height: 10}}
			if tc.sender != nil {
				queries = append(queries, abci.RequestQuery{Path: "account", Data: tc.sender.Bytes(), Height: 10})
			}
			require.Equal(t, queries, f.queries)
		})
	}
}

func TestEthEstimateInvalidMinimum(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	for _, field := range []string{"", `,"minTrxGas":null`, `,"minTrxGas":7000`, `,"minTrxGas":"bad"`, `,"minTrxGas":"0"`, `,"minTrxGas":"-1"`, `,"minTrxGas":"9223372036854775808"`} {
		f.govValues = map[int64][]byte{10: []byte(`{"blockGasLimit":"120000000","gasPrice":"1"` + field + `}`)}
		f.queries = nil
		params := `[{"to":"0x0000000000000000000000000000000000001234"},"0xa"]`
		resp := ethServerRequest(t, handler, "eth_estimateGas", params)
		require.NotNil(t, resp.Error, field)
		require.Equal(t, -32000, resp.Error.Code)
		require.Contains(t, resp.Error.Message, "minTrxGas")
		require.Empty(t, resp.Result)
		require.Len(t, f.queries, 3)
		require.Equal(t, "gov_params", f.queries[2].Path)
		require.Nil(t, ethServerRequest(t, handler, "eth_call", params).Error)
	}
}
