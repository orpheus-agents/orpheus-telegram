package telemetry

import "testing"

func TestChat(t *testing.T) {
	if first := Chat(77); first == "77" || first != Chat(77) || Chat(77) == Chat(78) || Chat(-123) != "-123" {
		t.Fatal("incorrect chat identity")
	}
}
