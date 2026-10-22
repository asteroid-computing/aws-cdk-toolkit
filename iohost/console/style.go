// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import "strings"

// style is an ANSI SGR style: the codes that turn it on and off.
// The values are the codes upstream's colour library (chalk) writes.
type style struct{ on, off string }

var (
	red    = style{"\x1b[31m", "\x1b[39m"}
	green  = style{"\x1b[32m", "\x1b[39m"}
	yellow = style{"\x1b[33m", "\x1b[39m"}
	cyan   = style{"\x1b[36m", "\x1b[39m"}
	grey   = style{"\x1b[90m", "\x1b[39m"}
	bold   = style{"\x1b[1m", "\x1b[22m"}
	plain  = style{}
)

// paint returns s in style st when color is set, and s unchanged otherwise.
// Like chalk, it paints nothing for an empty string, and it closes and reopens the style around each line break so every line is styled on its own.
func paint(color bool, st style, s string) string {
	if !color || s == "" || st == plain {
		return s
	}
	return st.on + strings.ReplaceAll(s, "\n", st.off+"\n"+st.on) + st.off
}
