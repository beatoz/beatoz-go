package eth

import (
	"bytes"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/rs/cors"
)

func newEthRPCHandler(corsOrigins []string) (http.Handler, error) {
	server, err := newEthRPCServer()
	if err != nil {
		return nil, err
	}
	var handler http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.ContentLength == 0 && r.URL.RawQuery == "" {
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "GET, POST")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength > httpBodyLimit {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		body, err := readEthHTTPBody(w, r)
		var replay io.Reader = bytes.NewReader(body)
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			if r.ContentLength < 0 {
				http.Error(w, "unable to read request body", http.StatusBadRequest)
				return
			}
			// Geth handles fixed-length read errors after any complete JSON prefix.
			replay = io.MultiReader(replay, ethBodyReadError{err})
		}
		mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err == nil && (mediaType == "application/json" || mediaType == "application/json-rpc" || mediaType == "application/jsonrequest") {
			if id, message := requestLimits(body); message != "" {
				writeRequestLimitError(w, id, message)
				return
			}
		}
		r.Body = io.NopCloser(replay)
		r.ContentLength = int64(len(body))
		server.ServeHTTP(w, r)
	})
	if len(corsOrigins) > 0 {
		handler = cors.New(cors.Options{
			AllowedOrigins: corsOrigins,
			AllowedMethods: []string{http.MethodPost, http.MethodOptions},
			AllowedHeaders: []string{"Content-Type"},
		}).Handler(handler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		handler.ServeHTTP(w, r)
	}), nil
}

type ethBodyReadError struct{ err error }

func (e ethBodyReadError) Read([]byte) (int, error) { return 0, e.err }

func readEthHTTPBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	buf := bytes.NewBuffer(make([]byte, 0, min(max(r.ContentLength, 0)+1, 64<<10)))
	_, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, httpBodyLimit))
	return buf.Bytes(), err
}
