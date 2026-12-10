package app

import (
	"strings"
	"testing"
)

func TestPromptMarksUserTurns(t *testing.T) {
	messages := []map[string]interface{}{
		{"role": "user", "content": "给我出个谜语"},
		{"role": "assistant", "content": "当然。\n\n什么东西越洗越脏？"},
		{"role": "user", "content": ""},
		{"content": "1"},
	}
	prompt, latest := messagesToPrompt(messages, nil, nil)
	want := "[User]: 给我出个谜语\n\n[Assistant]: 当然。\n\n什么东西越洗越脏？\n\n[User]: 1"
	if prompt != want || latest != "1" {
		t.Fatalf("prompt = %q, latest = %q", prompt, latest)
	}
}

func TestContextFileMarksInlineUserTurn(t *testing.T) {
	const budget = 24000
	prompt := contextFilePrompt("1", budget)
	if !strings.HasSuffix(prompt, "instruction, not user input.\n\n[User]: 1") {
		t.Errorf("inline prompt = %q", prompt)
	}

	latest := strings.Repeat("a", latestInlineLimit(budget))
	prompt = contextFilePrompt(latest, budget)
	if strings.Contains(prompt, "[User]:") || !strings.Contains(prompt, "read it from there") {
		t.Errorf("over-limit inline prompt = %q", prompt)
	}
}
