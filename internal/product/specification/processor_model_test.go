package specification

import "testing"

// The administrator may type the 处理器型号 shown on the ordering page. A supplier sync must
// only fill that field in when it is empty, otherwise the edit disappears on the next run while
// every other field still follows the upstream catalogue.
func TestKeepLocalProcessorModel(t *testing.T) {
	if got := keepLocalProcessorModel("企业级·铂金 2 核", "Xeon Platinum 8272CL"); got != "企业级·铂金 2 核" {
		t.Fatalf("edited text must win, got %q", got)
	}
	if got := keepLocalProcessorModel("  ", "Xeon Platinum 8272CL"); got != "Xeon Platinum 8272CL" {
		t.Fatalf("blank local text must take the upstream name, got %q", got)
	}
	if got := keepLocalProcessorModel("", "Xeon Gold 系列"); got != "Xeon Gold 系列" {
		t.Fatalf("empty local text must take the upstream name, got %q", got)
	}
}
