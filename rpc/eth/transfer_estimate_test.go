package eth_test

import (
	"encoding/json"
	"fmt"
	"math/big"
	"testing"

	"github.com/beatoz/beatoz-go/cmd/config"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/node"
	"github.com/beatoz/beatoz-go/rpc/eth"
	"github.com/beatoz/beatoz-go/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
	"github.com/tendermint/tendermint/proxy"
)

type estimateQuery struct {
	proxy.AppConnQuery
	result *abci.ResponseQuery
	paths  []string
}

func (q *estimateQuery) QuerySync(req abci.RequestQuery) (*abci.ResponseQuery, error) {
	q.paths = append(q.paths, req.Path)
	res, err := q.AppConnQuery.QuerySync(req)
	if req.Path == "eth_estimateGas" {
		q.result = res
	}
	return res, err
}

func TestTransferEstimateInApp(t *testing.T) {
	key, err := crypto.ToECDSA(common.LeftPadBytes([]byte{1}, 32))
	require.NoError(t, err)
	from := crypto.PubkeyToAddress(key.PublicKey)
	to := common.HexToAddress("0x1234")
	params := ctrlertypes.DefaultGovParams()
	params.SetValue(func(p *ctrlertypes.GovParamsProto) { p.MinTrxGas = 40_000 })
	state, err := jsonx.Marshal(&genesis.GenesisAppState{
		GovParams:    params,
		AssetHolders: []*genesis.GenesisAssetHolder{{Address: from.Bytes(), Balance: types.ToGrans(1)}},
	})
	require.NoError(t, err)
	cfg := config.DefaultConfig("1234")
	cfg.SetRoot(t.TempDir())
	app := node.NewBeatozApp(cfg, log.NewNopLogger())
	client := node.NewBeatozLocalClient(nil, nil, app)
	app.SetLocalClient(client)
	require.NoError(t, app.Bootstrap())
	app.InitChain(abci.RequestInitChain{
		ChainId: cfg.ChainIdHex(), InitialHeight: 1, AppStateBytes: state,
		ConsensusParams: &abci.ConsensusParams{Block: &abci.BlockParams{MaxBytes: 22020096, MaxGas: params.BlockGasLimit()}},
		Validators:      abci.ValidatorUpdates{abci.UpdateValidator(crypto.CompressPubkey(&key.PublicKey), 1_000_000, "secp256k1")},
	})
	require.NoError(t, app.Start())
	t.Cleanup(func() { require.NoError(t, app.Stop()) })
	app.BeginBlock(abci.RequestBeginBlock{Header: tmproto.Header{Height: 1, ChainID: cfg.ChainIdHex()}})
	app.EndBlock(abci.RequestEndBlock{Height: 1})
	app.Commit()

	// The creation installs runtime code that emits one LOG0 on a data-less transfer.
	initCode := common.FromHex("6006600c60003960066000f360006000a000")
	contract := crypto.CreateAddress(from, 1)
	for nonce, tc := range []struct {
		to               *common.Address
		data             []byte
		evm              bool
		invalidRecipient bool
	}{
		{to: &to},
		{data: initCode, evm: true},
		{to: &contract, evm: true},
		{to: &to, data: []byte{1}, invalidRecipient: true},
	} {
		height := int64(nonce) + 1
		query := &estimateQuery{AppConnQuery: client}
		request, broadcast := eth.AppRPCRequests(t, query, height, app.CheckTx)
		args := map[string]string{"from": from.Hex(), "value": "0x1"}
		if tc.to != nil {
			args["to"] = tc.to.Hex()
		}
		if tc.data != nil {
			args["input"] = hexutil.Encode(tc.data)
		}
		body, err := json.Marshal([]map[string]string{args})
		require.NoError(t, err)
		response := request("eth_estimateGas", string(body))
		require.Equal(t, []string{"block_height", "eth_estimateGas"}, query.paths)
		require.NotNil(t, query.result)
		require.Equal(t, abci.CodeTypeOK, query.result.Code, query.result.Log)
		var estimate ctrlertypes.VMCallResult
		require.NoError(t, jsonx.Unmarshal(query.result.Value, &estimate))
		var gas hexutil.Uint64
		if tc.invalidRecipient {
			require.NotNil(t, response.Error)
			require.Equal(t, -32000, response.Error.Code)
			require.Equal(t, "invalid account type", response.Error.Message)
			require.Equal(t, "invalid account type", estimate.Err)
			response = request("eth_call", string(body))
			require.Nil(t, response.Error)
			require.JSONEq(t, `"0x"`, string(response.Result))
			gas = 100_000
		} else {
			require.Nil(t, response.Error)
			require.NoError(t, json.Unmarshal(response.Result, &gas))
			require.Empty(t, estimate.Err)
			require.EqualValues(t, estimate.UsedGas, gas)
			if tc.to == nil {
				require.Greater(t, estimate.UsedGas, params.MinTrxGas())
			} else {
				require.EqualValues(t, params.MinTrxGas(), gas)
				if tc.evm {
					call := ctrlertypes.EthCallRequest{From: from, To: *tc.to, Gas: 39_999}
					call.Value[31] = 1
					resp, err := client.QuerySync(abci.RequestQuery{Path: "eth_call", Data: call.Encode(), Height: height})
					require.NoError(t, err)
					require.Equal(t, abci.CodeTypeOK, resp.Code, resp.Log)
					var execution ctrlertypes.VMCallResult
					require.NoError(t, jsonx.Unmarshal(resp.Value, &execution))
					require.Empty(t, execution.Err)
					require.EqualValues(t, 21_381, execution.UsedGas)
					require.Less(t, execution.UsedGas, int64(gas))
				}
			}
		}

		tx := ethtypes.NewTx(&ethtypes.LegacyTx{
			Nonce: uint64(nonce), To: tc.to, Data: tc.data, Value: big.NewInt(1), Gas: uint64(gas), GasPrice: params.GasPrice().ToBig(),
		})
		signed, err := ethtypes.SignTx(tx, ethtypes.NewEIP155Signer(cfg.ChainId().ToBig()), key)
		require.NoError(t, err)
		raw, err := signed.MarshalBinary()
		require.NoError(t, err)
		response = request("eth_sendRawTransaction", fmt.Sprintf(`[%q]`, hexutil.Encode(raw)))
		encoded, check := broadcast()
		if tc.invalidRecipient {
			require.NotEqual(t, abci.CodeTypeOK, check.Code)
			require.Contains(t, check.Log, "invalid account type")
			require.NotNil(t, response.Error)
			require.Equal(t, -32000, response.Error.Code)
			require.Equal(t, check.Log, response.Error.Message)
			continue
		}
		require.Nil(t, response.Error)
		require.JSONEq(t, fmt.Sprintf("%q", signed.Hash()), string(response.Result))

		require.Equal(t, abci.CodeTypeOK, check.Code, check.Log)
		var delivered *abci.ResponseDeliverTx
		client.SetResponseCallback(func(_ *abci.Request, resp *abci.Response) { delivered = resp.GetDeliverTx() })
		app.BeginBlock(abci.RequestBeginBlock{Header: tmproto.Header{Height: height + 1, ChainID: cfg.ChainIdHex()}})
		app.DeliverTx(abci.RequestDeliverTx{Tx: encoded})
		app.EndBlock(abci.RequestEndBlock{Height: height + 1})
		require.NotNil(t, delivered)
		require.Equal(t, abci.CodeTypeOK, delivered.Code, delivered.Log)
		require.EqualValues(t, gas, delivered.GasWanted)
		var evmEvents []abci.Event
		for _, event := range delivered.Events {
			if event.Type == "evm" {
				evmEvents = append(evmEvents, event)
			}
		}
		if tc.evm {
			require.Len(t, evmEvents, 1)
			require.Contains(t, evmEvents[0].Attributes, abci.EventAttribute{
				Key: []byte("contractAddress"), Value: []byte(fmt.Sprintf("%x", contract[:])),
			})
			require.Positive(t, delivered.GasUsed)
			require.LessOrEqual(t, delivered.GasUsed, int64(gas))
		} else {
			require.Empty(t, evmEvents)
			require.EqualValues(t, gas, check.GasUsed)
			require.EqualValues(t, gas, delivered.GasUsed)
		}
		app.Commit()
	}
}
