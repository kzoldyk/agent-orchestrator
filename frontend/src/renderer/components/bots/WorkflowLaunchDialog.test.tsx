import { describe, expect, it } from "vitest";
import { compileWorkflowPrompt } from "./WorkflowLaunchDialog";

describe("compileWorkflowPrompt", () => {
	it("keeps step order, role instructions, worker picks and the final step", () => {
		const prompt = compileWorkflowPrompt(
			"Fix the login bug",
			[{ roleId: "custom:research", harness: "codex", model: "o3" }, { roleId: "custom:test" }],
			[
				{ id: "custom:research", name: "Research", instructions: "Find the cause." },
				{ id: "custom:test", name: "Test", instructions: "Run the focused suite.", harness: "claude-code" },
			],
			"Repeat tests after fixes.",
			"Open a PR after validation.",
		);
		expect(prompt).toContain("Goal: Fix the login bug");
		expect(prompt.indexOf("1. Research")).toBeLessThan(prompt.indexOf("2. Test"));
		expect(prompt).toContain("Preferred worker: codex, model o3.");
		expect(prompt).toContain("Preferred worker: claude-code.");
		expect(prompt).toContain("Iteration: Repeat tests after fixes.");
		expect(prompt).toContain("Final step: Open a PR after validation.");
	});
});
