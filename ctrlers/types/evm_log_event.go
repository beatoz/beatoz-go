package types

import (
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	abci "github.com/tendermint/tendermint/abci/types"
)

// These constants define the ABCI event type and attribute keys for EVM logs.
const (
	EVMLogEventType          = "evm"
	EVMLogContractAddressKey = "contractAddress"
	EVMLogDataKey            = "data"
	EVMLogTopicKeyPrefix     = "topic."
)

// IsEVMLogEvent excludes the deployment marker emitted by a creation without logs.
func IsEVMLogEvent(event abci.Event) bool {
	return event.Type == EVMLogEventType && !(len(event.Attributes) == 1 && string(event.Attributes[0].Key) == EVMLogContractAddressKey)
}

// DecodeEVMLogEvent assumes IsEVMLogEvent accepted the event. A lone
// contractAddress deployment marker would otherwise decode as an empty log.
func DecodeEVMLogEvent(event abci.Event) (*ethtypes.Log, error) {
	log := &ethtypes.Log{Topics: make([]common.Hash, 0)}
	topics := make(map[int]common.Hash)
	var addressSeen, dataSeen bool
	for _, attr := range event.Attributes {
		key, value := string(attr.Key), string(attr.Value)
		switch {
		case key == EVMLogContractAddressKey:
			decoded, err := hex.DecodeString(value)
			if err != nil || len(decoded) != common.AddressLength || addressSeen {
				return nil, fmt.Errorf("invalid or duplicate contractAddress")
			}
			log.Address, addressSeen = common.BytesToAddress(decoded), true
		case key == EVMLogDataKey:
			decoded, err := hex.DecodeString(value)
			if err != nil || dataSeen {
				return nil, fmt.Errorf("invalid or duplicate data")
			}
			log.Data, dataSeen = decoded, true
		case strings.HasPrefix(key, EVMLogTopicKeyPrefix):
			suffix := strings.TrimPrefix(key, EVMLogTopicKeyPrefix)
			index, err := strconv.Atoi(suffix)
			if err != nil || index < 0 || strconv.Itoa(index) != suffix {
				return nil, fmt.Errorf("invalid topic index %q", suffix)
			}
			decoded, err := hex.DecodeString(value)
			if err != nil || len(decoded) != common.HashLength {
				return nil, fmt.Errorf("invalid topic.%d", index)
			}
			if _, exists := topics[index]; exists {
				return nil, fmt.Errorf("duplicate topic.%d", index)
			}
			topics[index] = common.BytesToHash(decoded)
		}
	}
	if !addressSeen {
		return nil, fmt.Errorf("missing contractAddress")
	}
	for i := 0; i < len(topics); i++ {
		topic, ok := topics[i]
		if !ok {
			return nil, fmt.Errorf("missing topic.%d", i)
		}
		log.Topics = append(log.Topics, topic)
	}
	return log, nil
}
