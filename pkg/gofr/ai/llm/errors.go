package llm

import "errors"

var (
	errNotConnected     = errors.New("llm: client not connected, call Connect first")
	errRequestFailed    = errors.New("llm: request failed")
	errUnexpectedStatus = errors.New("llm: unexpected status code")
	errEncodeRequest    = errors.New("llm: failed to encode request")
	errDecodeResponse   = errors.New("llm: failed to decode response")
	errStreamRead       = errors.New("llm: stream read failed")
	errProvider         = errors.New("llm: provider returned an error")
	errUnknownProvider  = errors.New("llm: unknown provider and no BaseURL set")

	errPartRole      = errors.New("llm: only a user message can have parts")
	errPartSource    = errors.New("llm: a part needs exactly one of Data and URL")
	errPartPDFURL    = errors.New("llm: a PDF must be sent as Data, not by URL")
	errPartMediaType = errors.New("llm: unsupported media type for a part")
)
