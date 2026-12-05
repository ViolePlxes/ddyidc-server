package product

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNormalizeGroupBadgeTrimsAndLowercases(t *testing.T) {
	input := &groupInput{BadgeText: "  热销 ", BadgeVariant: " GREEN ", BadgeAppearance: "Dot"}

	text, variant, appearance := normalizeGroupBadge(input)

	if text != "热销" || variant != "green" || appearance != "dot" {
		t.Fatalf("normalizeGroupBadge = %q/%q/%q, want 热销/green/dot", text, variant, appearance)
	}
}

func TestValidateGroupInputAcceptsBadge(t *testing.T) {
	input := &groupInput{Name: "云服务器", BadgeText: "热销", BadgeVariant: "orange", BadgeAppearance: "dot"}
	recorder := httptest.NewRecorder()

	_, _, ok := validateGroupInput(recorder, input)

	if !ok {
		t.Fatalf("valid badge rejected: %s", recorder.Body.String())
	}
}

func TestValidateGroupInputRejectsBadgeWithoutText(t *testing.T) {
	input := &groupInput{Name: "云服务器", BadgeVariant: "orange"}
	recorder := httptest.NewRecorder()

	_, _, ok := validateGroupInput(recorder, input)

	if ok {
		t.Fatal("badge colour without text must be rejected")
	}
	if !strings.Contains(recorder.Body.String(), "徽标文字") {
		t.Fatalf("unexpected message: %s", recorder.Body.String())
	}
}

func TestValidateGroupInputRejectsUnknownBadgeVariant(t *testing.T) {
	input := &groupInput{Name: "云服务器", BadgeText: "热销", BadgeVariant: "chartreuse"}
	recorder := httptest.NewRecorder()

	_, _, ok := validateGroupInput(recorder, input)

	if ok {
		t.Fatal("unknown badge colour must be rejected")
	}
}

func TestValidateGroupInputRejectsUnknownBadgeAppearance(t *testing.T) {
	input := &groupInput{Name: "云服务器", BadgeText: "热销", BadgeAppearance: "glow"}
	recorder := httptest.NewRecorder()

	_, _, ok := validateGroupInput(recorder, input)

	if ok {
		t.Fatal("unknown badge appearance must be rejected")
	}
}

func TestValidateGroupInputRejectsLongBadgeText(t *testing.T) {
	input := &groupInput{Name: "云服务器", BadgeText: strings.Repeat("新", 17)}
	recorder := httptest.NewRecorder()

	_, _, ok := validateGroupInput(recorder, input)

	if ok {
		t.Fatal("badge text longer than 16 runes must be rejected")
	}
}
