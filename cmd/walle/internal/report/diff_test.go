// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"strings"
	"testing"
)

func lines(n int, prefix string) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "%s%d\n", prefix, i)
	}
	return b.String()
}

func TestUnified(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n15\n16\n17\n18\n19\n20\n"
	b := "1\n2\nthree\n4\n5\n6\n7\n8\n9\n10\n11\n12\n13\n14\n15\n16\n18\n19\n20\n21\n"
	want := `--- a/f
+++ b/f
@@ -1,6 +1,6 @@
 1
 2
-3
+three
 4
 5
 6
@@ -14,7 +14,7 @@
 14
 15
 16
-17
 18
 19
 20
+21
`
	if got := unified([]byte(a), []byte(b), "f"); got != want {
		t.Errorf("unified =\n%s\nwant\n%s", got, want)
	}

	// Changes no more than 2*diffContext lines apart share a hunk.
	a = "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	b = "1\nTWO\n3\n4\n5\n6\n7\n8\nNINE\n10\n"
	want = "--- a/f\n+++ b/f\n@@ -1,10 +1,10 @@\n 1\n-2\n+TWO\n 3\n 4\n 5\n 6\n 7\n 8\n-9\n+NINE\n 10\n"
	if got := unified([]byte(a), []byte(b), "f"); got != want {
		t.Errorf("unified =\n%s\nwant\n%s", got, want)
	}

	// Seven unchanged lines between changes split them.
	a = "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	b = "ONE\n2\n3\n4\n5\n6\n7\n8\n9\nTEN\n"
	want = "--- a/f\n+++ b/f\n@@ -1,4 +1,4 @@\n-1\n+ONE\n 2\n 3\n 4\n@@ -7,4 +7,4 @@\n 7\n 8\n 9\n-10\n+TEN\n"
	if got := unified([]byte(a), []byte(b), "f"); got != want {
		t.Errorf("unified =\n%s\nwant\n%s", got, want)
	}

	if got, want := unified(nil, []byte("x\ny\n"), "new.ts"), "--- /dev/null\n+++ b/new.ts\n@@ -0,0 +1,2 @@\n+x\n+y\n"; got != want {
		t.Errorf("added file: %q, want %q", got, want)
	}
	if got, want := unified([]byte("x\n"), nil, "old.ts"), "--- a/old.ts\n+++ /dev/null\n@@ -1,1 +0,0 @@\n-x\n"; got != want {
		t.Errorf("removed file: %q, want %q", got, want)
	}
	if got, want := unified([]byte("x\n"), []byte("x\n"), "same"), "--- a/same\n+++ b/same\n"; got != want {
		t.Errorf("unchanged file: %q, want %q", got, want)
	}
}

// TestLineDiffMinimal checks the diff is a shortest edit: every line of the longest common subsequence is kept.
func TestLineDiffMinimal(t *testing.T) {
	a := strings.Split(strings.TrimSuffix(lines(200, "a"), "\n"), "\n")
	b := append([]string{"new"}, a[:50]...)
	b = append(b, a[60:150]...)
	b = append(b, "inserted", "lines")
	b = append(b, a[150:]...)
	ops := lineDiff(a, b)
	var kept, removed, added int
	var gotA, gotB []string
	for _, o := range ops {
		switch o.kind {
		case ' ':
			kept++
			gotA, gotB = append(gotA, o.line), append(gotB, o.line)
		case '-':
			removed++
			gotA = append(gotA, o.line)
		case '+':
			added++
			gotB = append(gotB, o.line)
		}
	}
	if strings.Join(gotA, "\n") != strings.Join(a, "\n") || strings.Join(gotB, "\n") != strings.Join(b, "\n") {
		t.Fatal("the ops don't rebuild both sides")
	}
	if kept != 190 || removed != 10 || added != 3 {
		t.Errorf("kept %d, removed %d, added %d; want 190, 10, 3", kept, removed, added)
	}
}
