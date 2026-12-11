package rpc

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	"github.com/tendermint/tendermint/proxy"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmrpcserver "github.com/tendermint/tendermint/rpc/jsonrpc/server"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

type ethLegacyQueryFixture struct {
	proxy.AppConnQuery
	appHeight int64
}

func (f *ethLegacyQueryFixture) QuerySync(req abci.RequestQuery) (*abci.ResponseQuery, error) {
	if req.Path != "block_height" {
		return nil, fmt.Errorf("unexpected query %s", req.Path)
	}
	value := make([]byte, 8)
	binary.BigEndian.PutUint64(value, uint64(f.appHeight))
	return &abci.ResponseQuery{Value: value}, nil
}

func ethTestLegacyRPCHandler(t *testing.T) http.Handler {
	t.Helper()
	previous := tmrpccore.Routes
	t.Cleanup(func() { tmrpccore.Routes = previous })
	// Isolate AddEthRoutes: Tendermint's native net_info also has a net_ prefix.
	tmrpccore.Routes = make(map[string]*tmrpcserver.RPCFunc)
	AddEthRoutes()
	mux := http.NewServeMux()
	tmrpcserver.RegisterRPCFuncs(mux, tmrpccore.Routes, log.NewNopLogger())
	return mux
}

// TestLegacyEthRouteSurface pins AddEthRoutes registrations on an isolated map,
// since Tendermint's own net_info shares the net_ prefix. Routes added directly
// in AddRoutes are not caught here.
func TestLegacyEthRouteSurface(t *testing.T) {
	ethTestLegacyRPCHandler(t)
	var methods []string
	for name := range tmrpccore.Routes {
		if strings.HasPrefix(name, "eth_") || strings.HasPrefix(name, "net_") || strings.HasPrefix(name, "web3_") {
			methods = append(methods, name)
		}
	}
	require.ElementsMatch(t, []string{"eth_chainId", "eth_blockNumber", "eth_getBlockByNumber"}, methods)
}

func TestLegacyEthBlockNumberIsDecimal(t *testing.T) {
	fixture := &ethLegacyQueryFixture{appHeight: 12345}
	tmrpccore.SetEnvironment(&tmrpccore.Environment{ProxyAppQuery: fixture})
	t.Cleanup(func() { tmrpccore.SetEnvironment(nil) })
	handler := ethTestLegacyRPCHandler(t)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	require.Equal(t, http.StatusOK, recorder.Code)
	var response struct {
		JSONRPC string               `json:"jsonrpc"`
		ID      json.RawMessage      `json:"id"`
		Result  json.RawMessage      `json:"result"`
		Error   *tmrpctypes.RPCError `json:"error"`
	}
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	require.Equal(t, "2.0", response.JSONRPC)
	require.Equal(t, "1", string(response.ID))
	require.Nil(t, response.Error)
	require.JSONEq(t, `"12345"`, string(response.Result))
}
