package test

import (
	"context"
	"encoding/json"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/rpc"
	"github.com/stretchr/testify/require"
)

func Test_EthRPC_WebSocketTransferAndLogs(t *testing.T) {
	// All in-process RPC ports read the last peer's committed state.
	peer := peers[len(peers)-1]
	httpClient := ethClient(t, peer)
	from := fundedEthAccount(t)
	token := deployEthToken(t, httpClient, from)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	ws, err := rpc.DialWebsocket(ctx, peer.EthWSURL(), "")
	require.NoError(t, err)
	defer ws.Close()
	heads, logs := make(chan json.RawMessage, 32), make(chan json.RawMessage, 4)
	headSub, err := ws.EthSubscribe(ctx, heads, "newHeads")
	require.NoError(t, err)
	defer headSub.Unsubscribe()
	filter := map[string]any{"address": token.address, "topics": []common.Hash{transferTopic()}}
	logSub, err := ws.EthSubscribe(ctx, logs, "logs", filter)
	require.NoError(t, err)
	defer logSub.Unsubscribe()
	to := newEthAccount(t).address
	hash := from.send(t, ws, from.transaction(t, httpClient, &to, big.NewInt(1), nil))
	transfer := waitEthReceipt(t, httpClient, hash, "0x1")
	call := token.transfer(t, ws, from, to, big.NewInt(7))
	var previous hexutil.Uint64
	for _, receipt := range []*ethReceipt{transfer, call} {
		for {
			var raw json.RawMessage
			select {
			case raw = <-heads:
			case err := <-headSub.Err():
				t.Fatalf("head subscription closed: %v", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			var head map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(raw, &head))
			var height hexutil.Uint64
			require.NoError(t, json.Unmarshal(head["number"], &height))
			if previous != 0 {
				require.Equal(t, previous+1, height, "non-contiguous head")
			}
			previous = height
			require.LessOrEqual(t, height, receipt.BlockNumber, "missed receipt block")
			var hash common.Hash
			require.NoError(t, json.Unmarshal(head["hash"], &hash))
			if hash != receipt.BlockHash {
				continue
			}
			block := ethResult[map[string]json.RawMessage](t, httpClient, "eth_getBlockByNumber", receipt.BlockNumber, false)
			for _, key := range []string{"transactions", "uncles", "size", "totalDifficulty"} {
				delete(block, key)
			}
			for _, key := range []string{"baseFeePerGas", "withdrawalsRoot", "blobGasUsed", "excessBlobGas", "parentBeaconBlockRoot"} {
				block[key] = json.RawMessage("null")
			}
			require.Equal(t, block, head)
			break
		}
	}
	filter["blockHash"] = call.BlockHash
	want := ethResult[[]json.RawMessage](t, httpClient, "eth_getLogs", filter)
	require.Len(t, want, 1)
	select {
	case event := <-logs:
		require.Equal(t, want[0], event)
	case err := <-logSub.Err():
		t.Fatalf("log subscription closed: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
