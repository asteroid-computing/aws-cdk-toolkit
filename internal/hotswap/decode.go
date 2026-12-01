// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package hotswap

import (
	"encoding/json/v2"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// decodeInput decodes v, an evaluated template value, into out, a pointer to an SDK input or one of its members, as the JavaScript SDK takes the untyped values upstream gives it.
// Members are matched to fields by name, ignoring case, so that CloudFormation's capitalised names match the SDK's, and a member with no field is dropped, as the JavaScript SDK's serializers drop it.
// A value whose JSON type doesn't fit its field is an error, so that the request isn't sent.
func decodeInput(v any, out any) error {
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, out, json.MatchCaseInsensitiveNames(true), json.RejectUnknownMembers(false)); err != nil {
		return fmt.Errorf("the template's value doesn't fit the API's input: %w", err)
	}
	return nil
}
