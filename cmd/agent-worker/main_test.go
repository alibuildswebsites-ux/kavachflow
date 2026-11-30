package main

import (
	"strings"
	"testing"
)

func TestParentOrchestratorInstructionDefinesMandatoryLifecycle(t *testing.T) {
	required := []string{
		"MANDATORY WORKFLOW FOR EVERY NON-TRIVIAL TASK",
		"Skill discovery comes BEFORE delegation",
		"discover_skills",
		"install_skill",
		"list_skills and load_skill",
		"load_skill_resource",
		"delegate_task WITHOUT agent_id",
		"wait_agent_message only when the parent has an exact grant",
		"send_agent_message, read_agent_messages, wait_agent_message and wait_agent_reply",
		"wait_agent_message to durably suspend",
		"Resolve every unanswered incoming request before waiting for an outbound reply",
		"prevent mutual-wait deadlocks",
		"Resolve every unanswered incoming request before waiting for an outbound reply",
		"prevent mutual-wait deadlocks",
		"inspect every durable child report",
		"Independently evaluate the specialist's output",
		"Never invent test results",
		"Do not add permissions, change quotas",
	}
	for _, phrase := range required {
		if !strings.Contains(parentOrchestratorInstruction, phrase) {
			t.Errorf("parent orchestrator instruction is missing mandatory workflow clause %q", phrase)
		}
	}
}
