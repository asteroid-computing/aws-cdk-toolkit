// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"net/http"
	"net/url"
	"strings"
)

// appSyncAPIs is the path of AppSync's GraphQL APIs in its REST-JSON protocol.
const appSyncAPIs = "/v1/apis/"

// appSyncCall returns the operation and parameters of a call to AppSync's REST-JSON protocol, by its method and path, with the API's ID and the other path members as parameters; it returns false for any other request.
//
//   - POST apis/{apiId}/types/{typeName}/resolvers/{fieldName}: UpdateResolver
//   - GET apis/{apiId}/functions: ListFunctions
//   - POST apis/{apiId}/functions/{functionId}: UpdateFunction
//   - POST apis/{apiId}/schemacreation: StartSchemaCreation
//   - GET apis/{apiId}/schemacreation: GetSchemaCreationStatus
//   - POST apis/{apiId}/apikeys/{id}: UpdateApiKey
func appSyncCall(r *http.Request) (string, url.Values, bool) {
	rest, ok := strings.CutPrefix(r.URL.Path, appSyncAPIs)
	if !ok {
		return "", nil, false
	}
	p := strings.Split(rest, "/")
	params := url.Values{"ApiId": {p[0]}}
	post, get := r.Method == http.MethodPost, r.Method == http.MethodGet
	switch {
	case post && len(p) == 5 && p[1] == "types" && p[3] == "resolvers":
		params.Set("TypeName", p[2])
		params.Set("FieldName", p[4])
		return "UpdateResolver", params, true
	case get && len(p) == 2 && p[1] == "functions":
		for k, v := range r.URL.Query() {
			params[k] = v
		}
		return "ListFunctions", params, true
	case post && len(p) == 3 && p[1] == "functions":
		params.Set("FunctionId", p[2])
		return "UpdateFunction", params, true
	case post && len(p) == 2 && p[1] == "schemacreation":
		return "StartSchemaCreation", params, true
	case get && len(p) == 2 && p[1] == "schemacreation":
		return "GetSchemaCreationStatus", params, true
	case post && len(p) == 3 && p[1] == "apikeys":
		params.Set("Id", p[2])
		return "UpdateApiKey", params, true
	}
	return "", nil, false
}
