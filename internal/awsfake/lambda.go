// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"net/http"
	"net/url"
	"strings"
)

// lambdaFunctions is the path of Lambda's functions in its REST-JSON protocol.
const lambdaFunctions = "/2015-03-31/functions/"

// lambdaCall returns the operation and parameters of a call to Lambda's REST-JSON protocol, by its method and path, with the function's name and an alias's name from the path; it returns false for any other request.
//
//   - GET functions/{name}: GetFunction
//   - GET functions/{name}/configuration: GetFunctionConfiguration
//   - PUT functions/{name}/code: UpdateFunctionCode
//   - PUT functions/{name}/configuration: UpdateFunctionConfiguration
//   - POST functions/{name}/versions: PublishVersion
//   - PUT functions/{name}/aliases/{alias}: UpdateAlias
//   - POST functions/{name}/invocations: Invoke
func lambdaCall(r *http.Request) (string, url.Values, bool) {
	rest, ok := strings.CutPrefix(r.URL.Path, lambdaFunctions)
	if !ok || rest == "" {
		return "", nil, false
	}
	name, sub, _ := strings.Cut(rest, "/")
	params := url.Values{"FunctionName": {name}}
	switch {
	case r.Method == http.MethodGet && sub == "":
		return "GetFunction", params, true
	case r.Method == http.MethodGet && sub == "configuration":
		return "GetFunctionConfiguration", params, true
	case r.Method == http.MethodPut && sub == "code":
		return "UpdateFunctionCode", params, true
	case r.Method == http.MethodPut && sub == "configuration":
		return "UpdateFunctionConfiguration", params, true
	case r.Method == http.MethodPost && sub == "versions":
		return "PublishVersion", params, true
	case r.Method == http.MethodPost && sub == "invocations":
		return "Invoke", params, true
	case r.Method == http.MethodPut && strings.HasPrefix(sub, "aliases/"):
		params.Set("Name", strings.TrimPrefix(sub, "aliases/"))
		return "UpdateAlias", params, true
	}
	return "", nil, false
}
