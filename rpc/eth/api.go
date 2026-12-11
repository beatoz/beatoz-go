package eth

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/common/math"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

type ethAPI struct{}
type netAPI struct{}
type web3API struct{}

func ethTMContext() *tmrpctypes.Context {
	return &tmrpctypes.Context{}
}

func (*ethAPI) ChainId() (*hexutil.Big, error) {
	id, err := ethChainID(ethTMContext())
	return (*hexutil.Big)(id), err
}

func (*ethAPI) BlockNumber() (hexutil.Uint64, error) {
	return ethBlockNumber(ethTMContext())
}

func (*ethAPI) Syncing() (json.RawMessage, error) {
	return ethSyncing(ethTMContext())
}

func (*ethAPI) Accounts() []common.Address {
	return []common.Address{}
}

func (*ethAPI) GetBalance(address common.Address, blockTag *ethBlockNumberOrHashParam) (*hexutil.Big, error) {
	return ethGetBalance(ethTMContext(), address, blockTag)
}

func (*ethAPI) GetTransactionCount(address common.Address, blockTag *ethBlockNumberOrHashParam) (hexutil.Uint64, error) {
	return ethGetTransactionCount(ethTMContext(), address, blockTag)
}

func (*ethAPI) GetCode(address common.Address, blockTag *ethBlockNumberOrHashParam) (hexutil.Bytes, error) {
	return ethGetCode(ethTMContext(), address, blockTag)
}

func (*ethAPI) GetStorageAt(address common.Address, slot string, blockTag *ethBlockNumberOrHashParam) (common.Hash, error) {
	return ethGetStorageAt(ethTMContext(), address, slot, blockTag)
}

func (*ethAPI) Call(args ethCallArgs, blockTag *ethBlockNumberOrHashParam) (hexutil.Bytes, error) {
	return ethCall(ethTMContext(), args, blockTag)
}

func (*ethAPI) EstimateGas(args ethCallArgs, blockTag *ethBlockNumberOrHashParam) (hexutil.Uint64, error) {
	return ethEstimateGas(ethTMContext(), args, blockTag)
}

func (*ethAPI) SendRawTransaction(ctx context.Context, data hexutil.Bytes) (common.Hash, error) {
	req := (&http.Request{}).WithContext(ctx)
	return ethSendRawTransaction(&tmrpctypes.Context{HTTPReq: req}, data)
}

func (*ethAPI) GetTransactionByHash(hash common.Hash) (*ethTransaction, error) {
	return ethGetTransactionByHash(ethTMContext(), hash)
}

func (*ethAPI) GetTransactionReceipt(hash common.Hash) (*ethReceipt, error) {
	return ethGetTransactionReceipt(ethTMContext(), hash)
}

func (*ethAPI) GetLogs(ctx context.Context, filter ethLogFilter) ([]*ethtypes.Log, error) {
	req := (&http.Request{}).WithContext(ctx)
	return ethGetLogs(&tmrpctypes.Context{HTTPReq: req}, filter)
}

func (*ethAPI) GetBlockByNumber(blockNumber ethBlockNumberParam, txDetails *bool) (json.RawMessage, error) {
	return ethGetBlockByNumber(ethTMContext(), blockNumber, txDetails != nil && *txDetails)
}

func (*ethAPI) GetBlockByHash(blockHash common.Hash, txDetails *bool) (json.RawMessage, error) {
	return ethGetBlockByHash(ethTMContext(), blockHash, txDetails != nil && *txDetails)
}

func (*ethAPI) GetBlockTransactionCountByNumber(blockNumber ethBlockNumberParam) (*hexutil.Uint64, error) {
	block, err := ethBlockByNumber(ethTMContext(), blockNumber)
	if err != nil {
		return nil, err
	}
	return ethBlockTransactionCount(block), nil
}

func (*ethAPI) GetBlockTransactionCountByHash(blockHash common.Hash) (*hexutil.Uint64, error) {
	block, err := ethBlockByHash(ethTMContext(), blockHash)
	if err != nil {
		return nil, err
	}
	return ethBlockTransactionCount(block), nil
}

func (*ethAPI) GetTransactionByBlockNumberAndIndex(blockNumber ethBlockNumberParam, index hexutil.Uint) (*ethTransaction, error) {
	ctx := ethTMContext()
	block, err := ethBlockByNumber(ctx, blockNumber)
	if err != nil {
		return nil, err
	}
	return ethBlockTransactionByIndex(ctx, block, uint64(index))
}

func (*ethAPI) GetTransactionByBlockHashAndIndex(blockHash common.Hash, index hexutil.Uint) (*ethTransaction, error) {
	ctx := ethTMContext()
	block, err := ethBlockByHash(ctx, blockHash)
	if err != nil {
		return nil, err
	}
	return ethBlockTransactionByIndex(ctx, block, uint64(index))
}

func (*ethAPI) GasPrice() (*hexutil.Big, error) {
	return ethGasPrice(ethTMContext())
}

func (*ethAPI) MaxPriorityFeePerGas() (hexutil.Uint64, error) {
	return ethMaxPriorityFeePerGas(ethTMContext())
}

func (*ethAPI) FeeHistory(blockCount ethFeeHistoryBlockCount, newestBlock ethBlockNumberParam, rewardPercentiles *json.RawMessage) (*ethFeeHistoryResult, error) {
	var percentiles []float64
	if rewardPercentiles != nil {
		if jsonArrayExceedsLimit(*rewardPercentiles, ethMaxRewardPercentiles) {
			return nil, errEthRewardPercentileLimit
		}
		if err := json.Unmarshal(*rewardPercentiles, &percentiles); err != nil {
			return nil, ethInvalidParams("invalid argument 2: %v", boundedNumberError(err))
		}
	}
	return ethFeeHistory(ethTMContext(), math.HexOrDecimal64(blockCount), newestBlock, percentiles)
}

func (*netAPI) Version() (string, error) {
	return ethNetVersion(ethTMContext())
}

func (*netAPI) Listening() (bool, error) {
	return ethNetListening(ethTMContext())
}

func (*netAPI) PeerCount() (hexutil.Uint64, error) {
	return ethNetPeerCount(ethTMContext())
}

func (*web3API) ClientVersion() (string, error) {
	return ethClientVersion(ethTMContext())
}

func (*web3API) Sha3(input hexutil.Bytes) common.Hash {
	return crypto.Keccak256Hash(input)
}

func newEthRPCServer() (*gethrpc.Server, error) {
	server := gethrpc.NewServer()
	// Bound batch work and response memory; a standalone geth server has no limits by default.
	server.SetBatchLimits(batchItemLimit, batchResponseSizeLimit)
	server.SetHTTPBodyLimit(httpBodyLimit)
	for _, service := range []struct {
		name string
		api  interface{}
	}{
		{"eth", &ethAPI{}},
		{"net", &netAPI{}},
		{"web3", &web3API{}},
	} {
		if err := server.RegisterName(service.name, service.api); err != nil {
			server.Stop()
			return nil, err
		}
	}
	return server, nil
}
