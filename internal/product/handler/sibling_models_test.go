package product

import (
	"strings"
	"testing"
)

// === 可拆卸：机型选项的单测 BEGIN ===
// The sibling list must be keyed on the spec suffix: 1:32:96 and 7:32:96 are siblings, 1:32:96 and
// 1:16:32 are not. The helper below is the same comparison the handler performs.
func sameSpec(packageKey, suffix string) bool {
	parts := strings.SplitN(packageKey, ":", 2)
	return len(parts) == 2 && parts[1] == suffix
}

func TestSiblingSpecMatching(t *testing.T) {
	base := "1:32:96"
	parts := strings.SplitN(base, ":", 2)
	suffix := parts[1]

	if !sameSpec("7:32:96", suffix) {
		t.Fatal("7:32:96 must be a sibling of 1:32:96")
	}
	if sameSpec("1:16:32", suffix) {
		t.Fatal("1:16:32 is a different spec and must not be a sibling")
	}
	if sameSpec("32:96", suffix) {
		t.Fatal("a key without a model prefix must not match")
	}
}

// === 可拆卸：机型选项的单测 END ===
