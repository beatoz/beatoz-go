package test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"testing"
	"time"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-sdk-go/vm"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	tmhttp "github.com/tendermint/tendermint/rpc/client/http"
	tmtypes "github.com/tendermint/tendermint/types"
)

func Test_EthRPC_ServerUp(t *testing.T) {
	client := ethClient(t, peers[0])
	chainID := peers[0].Config.ChainId()
	require.Equal(t, chainID.Hex(), ethResult[string](t, client, "eth_chainId"))
	require.Equal(t, chainID.Dec(), ethResult[string](t, client, "net_version"))

	height := ethResult[hexutil.Uint64](t, client, "eth_blockNumber")
	require.Positive(t, height)
	pollEth(t, "block after "+height.String(), func() bool {
		return ethResult[hexutil.Uint64](t, client, "eth_blockNumber") > height
	})
}

func Test_EthRPC_TransferRoundTrip(t *testing.T) {
	client := ethClient(t, peers[0])
	from := fundedEthAccount(t)
	to := newEthAccount(t).address
	// Use a nonzero nonce so a lookup that always returns zero fails.
	first := from.transaction(t, client, &to, big.NewInt(1), nil)
	waitEthReceipt(t, client, from.send(t, client, first), "0x1")
	value := big.NewInt(123)
	beforeFrom, beforeTo := ethBalance(t, client, from.address), ethBalance(t, client, to)

	tx := from.transaction(t, client, &to, value, nil)
	hash := from.send(t, client, tx)
	receipt := waitEthReceipt(t, client, hash, "0x1")
	var included struct {
		Hash        common.Hash
		BlockHash   common.Hash
		BlockNumber hexutil.Uint64
		From        common.Address
		To          *common.Address
		Value       hexutil.Big
		Nonce       string
		GasPrice    hexutil.Big
	}
	require.NoError(t, client.Call(&included, "eth_getTransactionByHash", hash))
	require.Equal(t, hash, included.Hash)
	require.Equal(t, receipt.BlockHash, included.BlockHash)
	require.Equal(t, receipt.BlockNumber, included.BlockNumber)
	require.Equal(t, from.address, included.From)
	require.Equal(t, tx.To, included.To)
	require.Equal(t, tx.Value, included.Value.ToInt())
	require.Equal(t, hexutil.EncodeUint64(tx.Nonce), included.Nonce)
	require.Equal(t, tx.GasPrice, included.GasPrice.ToInt())

	require.Positive(t, receipt.GasUsed)
	fee := new(big.Int).Mul(new(big.Int).SetUint64(uint64(receipt.GasUsed)), tx.GasPrice)
	spent := new(big.Int).Add(value, fee)
	require.Equal(t, new(big.Int).Sub(beforeFrom, spent), ethBalance(t, client, from.address))
	require.Equal(t, new(big.Int).Add(beforeTo, value), ethBalance(t, client, to))
	require.EqualValues(t, tx.Nonce+1, ethResult[hexutil.Uint64](t, client, "eth_getTransactionCount", from.address, "latest"))
}

func Test_EthRPC_ContractDeployAndCall(t *testing.T) {
	client := ethClient(t, peers[0])
	from := fundedEthAccount(t)
	token := deployEthToken(t, client, from)
	code := ethResult[hexutil.Bytes](t, client, "eth_getCode", token.address, "latest")
	require.NotEmpty(t, code)
	before := token.balanceOf(t, client, from.address)
	require.Positive(t, before.Sign())

	to := newEthAccount(t).address
	amount := big.NewInt(42)
	receipt := token.transfer(t, client, from, to, amount)
	require.Len(t, receipt.Logs, 1)
	var event ethtypes.Log
	require.NoError(t, json.Unmarshal(receipt.Logs[0], &event))
	require.Equal(t, token.address, event.Address)
	require.Equal(t, []common.Hash{transferTopic(), common.BytesToHash(from.address[:]), common.BytesToHash(to[:])}, event.Topics)
	require.Equal(t, common.BigToHash(amount).Bytes(), event.Data)
	require.Equal(t, amount, token.balanceOf(t, client, to))
	require.Equal(t, new(big.Int).Sub(before, amount), token.balanceOf(t, client, from.address))
}

func Test_EthRPC_Logs(t *testing.T) {
	client := ethClient(t, peers[0])
	from := fundedEthAccount(t)
	token := deployEthToken(t, client, from)
	receipt := token.transfer(t, client, from, newEthAccount(t).address, big.NewInt(42))
	require.Len(t, receipt.Logs, 1)
	for _, filter := range []map[string]any{
		{"fromBlock": receipt.BlockNumber, "toBlock": receipt.BlockNumber},
		{"blockHash": receipt.BlockHash},
	} {
		filter["address"] = token.address
		filter["topics"] = []common.Hash{transferTopic()}
		logs := ethResult[[]json.RawMessage](t, client, "eth_getLogs", filter)
		require.Len(t, logs, 1, "filter %v", filter)
		require.JSONEq(t, string(receipt.Logs[0]), string(logs[0]), "filter %v", filter)
	}
	var block struct{ LogsBloom ethtypes.Bloom }
	require.NoError(t, client.Call(&block, "eth_getBlockByNumber", receipt.BlockNumber, false))
	require.NotEqual(t, ethtypes.Bloom{}, receipt.LogsBloom)
	require.Equal(t, receipt.LogsBloom, block.LogsBloom)
}

func Test_EthRPC_HonestFailures(t *testing.T) {
	client := ethClient(t, peers[0])
	from := fundedEthAccount(t)
	to := newEthAccount(t).address
	valid := from.transaction(t, client, &to, big.NewInt(1), nil)
	before := ethBalance(t, client, from.address)
	nonce := ethResult[hexutil.Uint64](t, client, "eth_getTransactionCount", from.address, "latest")
	wrongNonce := *valid
	wrongNonce.Nonce++
	unaffordable := *valid
	unaffordable.Value = new(big.Int).Add(before, big.NewInt(1))
	for _, rejected := range []struct {
		tx     *ethtypes.LegacyTx
		reason string
	}{
		{&wrongNonce, "invalid nonce"},
		{&unaffordable, "insufficient fund"},
	} {
		raw := from.sign(t, rejected.tx)
		var hash common.Hash
		err := client.Call(&hash, "eth_sendRawTransaction", raw)
		var rpcErr rpc.Error
		require.ErrorAs(t, err, &rpcErr, "expected a JSON-RPC rejection")
		require.ErrorContains(t, rpcErr, rejected.reason)
		require.Equal(t, nonce, ethResult[hexutil.Uint64](t, client, "eth_getTransactionCount", from.address, "latest"))
		require.Equal(t, before, ethBalance(t, client, from.address))
	}

	token := deployEthToken(t, client, from)
	// Estimate a valid transfer because the overdrawn transfer reverts during estimation.
	tx := from.transaction(t, client, &token.address, big.NewInt(0), token.transferData(t, to, big.NewInt(1)))
	overdraw := new(big.Int).Add(token.balanceOf(t, client, from.address), big.NewInt(1))
	tx.Data = token.transferData(t, to, overdraw)
	before = ethBalance(t, client, from.address)
	receipt := waitEthReceipt(t, client, from.send(t, client, tx), "0x0")
	require.Positive(t, receipt.GasUsed)
	require.Less(t, uint64(receipt.GasUsed), tx.Gas, "revert should leave unused gas")
	require.Equal(t, []json.RawMessage{}, receipt.Logs)
	require.EqualValues(t, tx.Nonce+1, ethResult[hexutil.Uint64](t, client, "eth_getTransactionCount", from.address, "latest"))
	fee := new(big.Int).Mul(new(big.Int).SetUint64(uint64(receipt.GasUsed)), tx.GasPrice)
	require.Positive(t, fee.Sign())
	require.Equal(t, new(big.Int).Sub(before, fee), ethBalance(t, client, from.address))

	unknown := crypto.Keccak256Hash([]byte("unknown transaction"))
	for _, method := range []string{"eth_getTransactionReceipt", "eth_getTransactionByHash"} {
		require.JSONEq(t, "null", string(ethResult[json.RawMessage](t, client, method, unknown)), method)
	}
}

func Test_EthRPC_NativeCoexistence(t *testing.T) {
	client := ethClient(t, peers[0])
	from := fundedEthAccount(t)
	to := newEthAccount(t).address
	tx := from.transaction(t, client, &to, big.NewInt(1), nil)
	sdk, holder, gov := nativeEthFunder(t)
	native := web3.NewTrxTransfer(holder.Address(), to[:], holder.GetNonce(), gov.MinTrxGas(), gov.GasPrice(), uint256.NewInt(2))

	hash := from.send(t, client, tx)
	commit, err := holder.SendTxCommit(native, sdk)
	require.NoError(t, err)
	require.Zero(t, commit.CheckTx.Code, commit.CheckTx.Log)
	require.Zero(t, commit.DeliverTx.Code, commit.DeliverTx.Log)
	receipt := waitEthReceipt(t, client, hash, "0x1")
	nativeRPC, err := tmhttp.New(peers[0].RPCURL, "/websocket")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	query := fmt.Sprintf("tx.ethhash='%X'", hash[:])
	found, err := nativeRPC.TxSearch(ctx, query, false, nil, nil, "asc")
	require.NoError(t, err)
	require.Equal(t, 1, found.TotalCount)
	require.Len(t, found.Txs, 1)
	require.EqualValues(t, receipt.BlockNumber, found.Txs[0].Height)
	require.EqualValues(t, receipt.TransactionIndex, found.Txs[0].Index)

	encoded, err := native.Encode()
	require.NoError(t, err)
	nativeHash := common.BytesToHash(tmtypes.Tx(encoded).Hash())
	require.Equal(t, nativeHash, common.BytesToHash(commit.Hash))
	var block struct {
		Number       hexutil.Uint64
		Transactions []struct{ Hash common.Hash }
	}
	require.NoError(t, client.Call(&block, "eth_getBlockByNumber", hexutil.Uint64(commit.Height), true))
	require.EqualValues(t, commit.Height, block.Number)
	require.Contains(t, block.Transactions, struct{ Hash common.Hash }{nativeHash})
}

func Test_EthRPC_BlockReachesFollower(t *testing.T) {
	// Peer 0 validates and the process-wide RPC environment points to peer 2. Check peer 1's store.
	// A separate manual measurement covers cross-process RPC propagation.
	client := ethClient(t, peers[2])
	from := fundedEthAccount(t)
	to := newEthAccount(t).address
	hash := from.send(t, client, from.transaction(t, client, &to, big.NewInt(1), nil))
	receipt := waitEthReceipt(t, client, hash, "0x1")

	height := int64(receipt.BlockNumber)
	source := peers[2].nd.BlockStore().LoadBlock(height)
	require.NotNil(t, source)
	require.Less(t, uint64(receipt.TransactionIndex), uint64(len(source.Txs)))
	store := peers[1].nd.BlockStore()
	var block *tmtypes.Block
	pollEth(t, "follower's block "+receipt.BlockNumber.String(), func() bool {
		block = store.LoadBlock(height)
		return block != nil
	})
	require.Equal(t, receipt.BlockHash, common.BytesToHash(block.Hash()))
	require.Less(t, uint64(receipt.TransactionIndex), uint64(len(block.Txs)))
	require.Equal(t, source.Txs[receipt.TransactionIndex], block.Txs[receipt.TransactionIndex])
	var stored ctrlertypes.Trx
	require.NoError(t, stored.Decode(block.Txs[receipt.TransactionIndex]))
	storedHash, err := ctrlertypes.EthHash(&stored)
	require.NoError(t, err)
	require.Equal(t, hash.Bytes(), []byte(storedHash))
}

// In this in-process suite the last-started node serves every RPC port, so peer only selects a port.
func ethClient(t *testing.T, peer *PeerMock) *rpc.Client {
	t.Helper()
	client, err := rpc.DialHTTPWithClient(peer.EthRPCURL(), &http.Client{Timeout: 10 * time.Second})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

func ethResult[T any](t *testing.T, client *rpc.Client, method string, args ...any) T {
	t.Helper()
	var result T
	require.NoError(t, client.Call(&result, method, args...), method)
	return result
}

func pollEth(t *testing.T, description string, ready func() bool) {
	t.Helper()
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for !ready() {
		select {
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", description)
		case <-ticker.C:
		}
	}
}

type ethReceipt struct {
	TransactionHash  common.Hash
	TransactionIndex hexutil.Uint64
	BlockHash        common.Hash
	BlockNumber      hexutil.Uint64
	Status           string
	GasUsed          hexutil.Uint64
	ContractAddress  *common.Address
	Logs             []json.RawMessage
	LogsBloom        ethtypes.Bloom
}

func waitEthReceipt(t *testing.T, client *rpc.Client, hash common.Hash, status string) *ethReceipt {
	t.Helper()
	var receipt *ethReceipt
	pollEth(t, "receipt for "+hash.Hex(), func() bool {
		receipt = ethResult[*ethReceipt](t, client, "eth_getTransactionReceipt", hash)
		return receipt != nil
	})
	require.Equal(t, hash, receipt.TransactionHash)
	require.Equal(t, status, receipt.Status, "transaction %s", hash)
	require.NotEqual(t, common.Hash{}, receipt.BlockHash)
	require.Positive(t, receipt.BlockNumber)
	return receipt
}

func ethBalance(t *testing.T, client *rpc.Client, address common.Address) *big.Int {
	t.Helper()
	result := ethResult[hexutil.Big](t, client, "eth_getBalance", address, "latest")
	return result.ToInt()
}

type ethAccount struct {
	key     *ecdsa.PrivateKey
	address common.Address
}

func newEthAccount(t *testing.T) ethAccount {
	t.Helper()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	return ethAccount{key: key, address: crypto.PubkeyToAddress(key.PublicKey)}
}

func nativeEthFunder(t *testing.T) (*web3.BeatozWeb3, *web3.Wallet, *ctrlertypes.GovParams) {
	t.Helper()
	sdk := web3.NewBeatozWeb3(web3.NewHttpProvider(peers[0].RPCURL))
	holder := wallets[len(wallets)-1]
	require.NoError(t, holder.Unlock(peers[0].Pass))
	require.NoError(t, holder.SyncAccount(sdk))
	params, err := sdk.QueryGovParams()
	require.NoError(t, err)
	return sdk, holder, params
}

func fundedEthAccount(t *testing.T) ethAccount {
	t.Helper()
	account := newEthAccount(t)
	sdk, holder, gov := nativeEthFunder(t)
	result, err := holder.TransferCommit(account.address[:], gov.MinTrxGas(), gov.GasPrice(), types.ToGrans(10), sdk)
	require.NoError(t, err)
	require.Zero(t, result.CheckTx.Code, result.CheckTx.Log)
	require.Zero(t, result.DeliverTx.Code, result.DeliverTx.Log)
	return account
}

func (a ethAccount) transaction(t *testing.T, client *rpc.Client, to *common.Address, value *big.Int, data []byte) *ethtypes.LegacyTx {
	t.Helper()
	nonce := ethResult[hexutil.Uint64](t, client, "eth_getTransactionCount", a.address, "pending")
	price := ethResult[hexutil.Big](t, client, "eth_gasPrice")
	args := map[string]any{"from": a.address, "to": to, "value": (*hexutil.Big)(value), "gasPrice": &price, "data": hexutil.Bytes(data)}
	gas := ethResult[hexutil.Uint64](t, client, "eth_estimateGas", args)
	return &ethtypes.LegacyTx{Nonce: uint64(nonce), To: to, Value: value, Data: data, GasPrice: price.ToInt(), Gas: uint64(gas)}
}

func (a ethAccount) sign(t *testing.T, tx *ethtypes.LegacyTx) hexutil.Bytes {
	t.Helper()
	signer := ethtypes.NewEIP155Signer(peers[0].Config.ChainId().ToBig())
	signed, err := ethtypes.SignTx(ethtypes.NewTx(tx), signer, a.key)
	require.NoError(t, err)
	raw, err := signed.MarshalBinary()
	require.NoError(t, err)
	return raw
}

func (a ethAccount) send(t *testing.T, client *rpc.Client, tx *ethtypes.LegacyTx) common.Hash {
	t.Helper()
	raw := a.sign(t, tx)
	hash := ethResult[common.Hash](t, client, "eth_sendRawTransaction", raw)
	require.Equal(t, crypto.Keccak256Hash(raw), hash)
	return hash
}

type ethToken struct {
	contract *vm.EVMContract
	address  common.Address
}

func deployEthToken(t *testing.T, client *rpc.Client, from ethAccount) ethToken {
	t.Helper()
	contract, err := vm.NewEVMContract("./abi_erc20.json")
	require.NoError(t, err)
	args, err := contract.Pack("", "BeatozToken", "BZT")
	require.NoError(t, err)
	data := append(contract.GetBytecode(), args...)
	tx := from.transaction(t, client, nil, big.NewInt(0), data)
	receipt := waitEthReceipt(t, client, from.send(t, client, tx), "0x1")
	require.NotNil(t, receipt.ContractAddress)
	require.NotEqual(t, common.Address{}, *receipt.ContractAddress)
	return ethToken{contract: contract, address: *receipt.ContractAddress}
}

func (token ethToken) balanceOf(t *testing.T, client *rpc.Client, holder common.Address) *big.Int {
	t.Helper()
	data, err := token.contract.Pack("balanceOf", holder)
	require.NoError(t, err)
	args := map[string]any{"to": token.address, "data": hexutil.Bytes(data)}
	result := ethResult[hexutil.Bytes](t, client, "eth_call", args, "latest")
	require.Len(t, result, common.HashLength)
	return new(big.Int).SetBytes(result)
}

func (token ethToken) transferData(t *testing.T, to common.Address, amount *big.Int) []byte {
	t.Helper()
	data, err := token.contract.Pack("transfer", to, amount)
	require.NoError(t, err)
	return data
}

func (token ethToken) transfer(t *testing.T, client *rpc.Client, from ethAccount, to common.Address, amount *big.Int) *ethReceipt {
	t.Helper()
	tx := from.transaction(t, client, &token.address, big.NewInt(0), token.transferData(t, to, amount))
	return waitEthReceipt(t, client, from.send(t, client, tx), "0x1")
}

func transferTopic() common.Hash {
	return crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))
}
