// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"math"
	"net/http"
	"strings"

	"github.com/aws/smithy-go/encoding/cbor"
)

// The Smithy RPC v2 CBOR protocol, which some clients speak, such as CodeBuild's: a call posts to /service/<service>/operation/<operation> with the header Smithy-Protocol: rpc-v2-cbor, and its body and answer are CBOR.
// The fake records the call's body as JSON, and encodes the JSON body of its answer as CBOR, so that tests read and write JSON whatever the protocol.

// rpcv2CBOR is the value of the Smithy-Protocol header of the Smithy RPC v2 CBOR protocol.
const rpcv2CBOR = "rpc-v2-cbor"

// cborCall returns the operation of a call in the Smithy RPC v2 CBOR protocol, and its body as JSON; it returns false for any other request.
func cborCall(r *http.Request, body []byte) (string, string, bool) {
	if r.Header.Get("Smithy-Protocol") != rpcv2CBOR {
		return "", "", false
	}
	i := strings.LastIndex(r.URL.Path, "/operation/")
	if i < 0 {
		return "", "", false
	}
	op := r.URL.Path[i+len("/operation/"):]
	if len(body) == 0 {
		return op, "", true
	}
	v, err := cbor.Decode(body)
	if err != nil {
		return op, "", true
	}
	b, err := json.Marshal(fromCBOR(v), json.Deterministic(true))
	if err != nil {
		return op, "", true
	}
	return op, string(b), true
}

// fromCBOR returns a CBOR value as the value encoding/json writes the same: maps as objects, lists as arrays, blobs as base64 text, and a tagged value, such as a timestamp, as its content.
func fromCBOR(v cbor.Value) any {
	switch v := v.(type) {
	case cbor.Map:
		m := make(map[string]any, len(v))
		for k, x := range v {
			m[k] = fromCBOR(x)
		}
		return m
	case cbor.List:
		l := make([]any, len(v))
		for i, x := range v {
			l[i] = fromCBOR(x)
		}
		return l
	case cbor.String:
		return string(v)
	case cbor.Slice:
		return base64.StdEncoding.EncodeToString(v)
	case cbor.Uint:
		return uint64(v)
	case cbor.NegInt:
		return -int64(v)
	case cbor.Float32:
		return float64(v)
	case cbor.Float64:
		return float64(v)
	case cbor.Bool:
		return bool(v)
	case *cbor.Tag:
		return fromCBOR(v.Value)
	}
	return nil
}

// toCBOR encodes a JSON answer as CBOR, or returns it as it is when it isn't JSON.
func toCBOR(body string) string {
	if body == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return body
	}
	return string(cbor.Encode(cborValue(v)))
}

// cborValue returns a value encoding/json read as the CBOR value that encodes the same.
func cborValue(v any) cbor.Value {
	switch v := v.(type) {
	case map[string]any:
		m := make(cbor.Map, len(v))
		for k, x := range v {
			m[k] = cborValue(x)
		}
		return m
	case []any:
		l := make(cbor.List, len(v))
		for i, x := range v {
			l[i] = cborValue(x)
		}
		return l
	case string:
		return cbor.String(v)
	case float64:
		switch {
		case v == math.Trunc(v) && v >= 0 && v < 1<<63:
			return cbor.Uint(uint64(v))
		case v == math.Trunc(v) && v < 0 && v > -(1<<63):
			return cbor.NegInt(uint64(-v))
		}
		return cbor.Float64(v)
	case bool:
		return cbor.Bool(v)
	case nil:
		return &cbor.Nil{}
	}
	panic(fmt.Sprintf("awsfake: no CBOR for %T", v))
}
