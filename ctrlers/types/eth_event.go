package types

import (
	"github.com/beatoz/beatoz-go/types/bytes"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

const (
	TxEventType         = "tx"
	EthHashAttributeKey = "ethhash"
)

func EthHashIndexValue(hash bytes.HexBytes) string {
	return hash.String()
}

func EthHashEventAttribute(hash bytes.HexBytes) abcitypes.EventAttribute {
	return abcitypes.EventAttribute{
		Key: []byte(EthHashAttributeKey), Value: []byte(EthHashIndexValue(hash)), Index: true,
	}
}
