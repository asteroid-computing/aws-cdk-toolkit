// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import "strings"

// style is an ANSI SGR style: the codes that turn it on and off.
// The values are the codes upstream's colour library (chalk) writes; iohost/console holds the same table, but cfndiff imports neither iohost nor its console (EJ-1).
type style struct{ on, off string }

var (
	red       = style{"\x1b[31m", "\x1b[39m"}
	green     = style{"\x1b[32m", "\x1b[39m"}
	yellow    = style{"\x1b[33m", "\x1b[39m"}
	blue      = style{"\x1b[34m", "\x1b[39m"}
	magenta   = style{"\x1b[35m", "\x1b[39m"}
	cyan      = style{"\x1b[36m", "\x1b[39m"}
	grey      = style{"\x1b[90m", "\x1b[39m"}
	bold      = style{"\x1b[1m", "\x1b[22m"}
	italic    = style{"\x1b[3m", "\x1b[23m"}
	underline = style{"\x1b[4m", "\x1b[24m"}
)

// paint returns s in the styles, the first outermost, when color is set, and s unchanged otherwise.
// Like chalk, it paints nothing for an empty string, and it closes and reopens each style around a line break, so every line is styled on its own.
func paint(color bool, s string, styles ...style) string {
	if !color || s == "" {
		return s
	}
	for i := len(styles) - 1; i >= 0; i-- {
		st := styles[i]
		s = st.on + strings.ReplaceAll(s, "\n", st.off+"\n"+st.on) + st.off
	}
	return s
}
