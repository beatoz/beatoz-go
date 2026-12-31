package eth

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
)

// decodeArrayPrefix stops at limit+1 or returns the end of a complete, shorter array.
func decodeArrayPrefix(data []byte, limit int, decode func(*json.Decoder) error) (over bool, end int64) {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil || token != json.Delim('[') {
		return false, 0
	}
	for count := 1; dec.More(); count++ {
		if err := decode(dec); err != nil {
			return false, 0
		}
		if count > limit {
			return true, 0
		}
	}
	if token, err = dec.Token(); err != nil || token != json.Delim(']') {
		return false, 0
	}
	return false, dec.InputOffset()
}

func jsonArrayExceedsLimit(data []byte, limit int) bool {
	var item json.RawMessage
	over, _ := decodeArrayPrefix(data, limit, func(dec *json.Decoder) error {
		return dec.Decode(&item)
	})
	return over
}

type requestID struct {
	callID   json.RawMessage // usable for a batch count error
	tooLarge bool
}

func (id *requestID) UnmarshalJSON(data []byte) error {
	id.tooLarge = len(data) > requestIDLimit
	switch {
	case bytes.HasPrefix(data, []byte{'{'}), bytes.HasPrefix(data, []byte{'['}):
		id.callID = nil
	case id.tooLarge:
		id.callID = json.RawMessage("null")
	default:
		id.callID = append(id.callID[:0], data...)
	}
	return nil
}

type requestString struct {
	value    string
	tooLarge bool
}

func (field *requestString) UnmarshalJSON(data []byte) error {
	// A duplicate non-string field must preserve the previous string value.
	if !bytes.HasPrefix(data, []byte{'"'}) {
		return nil
	}
	// Even a single ASCII byte written as a Unicode escape takes at most six bytes.
	if len(data) > 6*requestMethodLimit+2 {
		*field = requestString{tooLarge: true}
		return nil
	}
	if err := json.Unmarshal(data, &field.value); err != nil {
		return err
	}
	field.tooLarge = len(field.value) > requestMethodLimit
	return nil
}

type requestEnvelope struct {
	ID     requestID     `json:"id"`
	Method requestString `json:"method"`
}

func (msg requestEnvelope) limitError() string {
	switch {
	case msg.ID.tooLarge:
		return "request id too large"
	case msg.Method.tooLarge:
		return "request method too large"
	}
	return ""
}

func batchRequestLimits(body []byte) (json.RawMessage, string) {
	var id json.RawMessage
	var message string
	over, end := decodeArrayPrefix(body, batchItemLimit, func(dec *json.Decoder) error {
		var msg struct {
			requestEnvelope
			Version requestString `json:"jsonrpc"`
		}
		if err := dec.Decode(&msg); err != nil {
			// All fields accept any JSON value. A type mismatch here is a non-object element.
			if _, ok := err.(*json.UnmarshalTypeError); ok {
				return nil
			}
			return err
		}
		if id == nil && msg.Version.value == "2.0" && (msg.Method.value != "" || msg.Method.tooLarge) {
			id = msg.ID.callID
		}
		if message == "" {
			message = msg.limitError()
		}
		return nil
	})
	if over {
		if id == nil {
			id = json.RawMessage("null")
		}
		return id, "batch too large"
	}
	// Decoding elements separately omits the outer array from the JSON nesting limit.
	if message != "" && end > 0 && end <= int64(len(body)) && json.Valid(body[:end]) {
		return nil, message
	}
	return nil, ""
}

// Decoding the body in place avoids buffering a second copy of large params.
// Only the first complete JSON value is served, so check that prefix even with trailing garbage.
func requestLimits(body []byte) (json.RawMessage, string) {
	body = bytes.TrimLeft(body, " \t\r\n")
	if bytes.HasPrefix(body, []byte{'['}) {
		return batchRequestLimits(body)
	}
	if !bytes.HasPrefix(body, []byte{'{'}) {
		return nil, ""
	}
	var msg requestEnvelope
	err := json.Unmarshal(body, &msg)
	if syntax, ok := err.(*json.SyntaxError); ok && syntax.Offset > 0 && syntax.Offset <= int64(len(body)) {
		// If trailing input caused the syntax error, the prefix is a complete value.
		err = json.Unmarshal(body[:syntax.Offset-1], &msg)
	}
	if err != nil {
		return nil, ""
	}
	return nil, msg.limitError()
}

func requestLimitResponse(batchID json.RawMessage, message string) ([]byte, error) {
	type rpcError struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	}
	type rpcResponse struct {
		Version string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   rpcError        `json:"error"`
	}
	response := rpcResponse{"2.0", batchID, rpcError{-32600, message}}
	var reply any = response
	if batchID != nil {
		reply = []rpcResponse{response}
	}
	return json.Marshal(reply)
}

func writeRequestLimitError(w http.ResponseWriter, batchID json.RawMessage, message string) {
	body, err := requestLimitResponse(batchID, message)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Transfer-Encoding", "identity")
	w.Write(body)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}
