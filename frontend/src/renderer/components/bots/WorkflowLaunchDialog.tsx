import { useEffect, useState } from "react";
import { AGENT_OPTIONS, agentLabel } from "../../lib/agent-options";
import { useQueryClient } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import type { components } from "../../../api/schema";
import { clientForSessionHost } from "../../lib/host-clients";
import { conversationQueryKey } from "../../hooks/useConversation";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "../ui/dialog";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Textarea } from "../ui/textarea";
import { Label } from "../ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "../ui/select";

type Config = components["schemas"]["ProjectConfig"];
type Role = NonNullable<Config["workflowRoles"]>[number];
type Step = NonNullable<Config["workflowPresets"]>[number]["steps"][number];
type Preset = NonNullable<Config["workflowPresets"]>[number];

const builtins = ["research", "planner", "feature", "testing", "validation", "reviewer", "end-to-end"] as const;

export function compileWorkflowPrompt(goal: string, steps: Step[], roles: Role[], loopNote: string, finalStep: string): string {
	const lines = ["Workflow request", `Goal: ${goal.trim()}`, "For each numbered step, spawn a normal worker task in this project with the role's instructions and preferred harness/model. Wait for its report before starting the next step:"];
	steps.forEach((step, index) => {
		const role = roles.find((item) => item.id === step.roleId);
		if (!role) return;
		lines.push(`${index + 1}. ${role.name}: ${role.instructions}`);
		const harness = step.harness || role.harness;
		const model = step.model || role.model;
		if (harness || model) lines.push(`   Preferred worker: ${harness || "project default"}${model ? `, model ${model}` : ""}.`);
	});
	if (loopNote.trim()) lines.push(`Iteration: ${loopNote.trim()}`);
	if (finalStep.trim()) lines.push(`Final step: ${finalStep.trim()}`);
	return lines.join("\n");
}

export function WorkflowLaunchDialog({ open, onOpenChange, projectId, hostId, sessionId }: {
	open: boolean;
	onOpenChange: (open: boolean) => void;
	projectId: string;
	hostId?: string;
	sessionId: string;
}) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const [config, setConfig] = useState<Config>({});
	const [revision, setRevision] = useState("");
	const [loading, setLoading] = useState(false);
	const [busy, setBusy] = useState(false);
	const [error, setError] = useState("");
	const [goal, setGoal] = useState("");
	const [steps, setSteps] = useState<Step[]>([{ roleId: "builtin:end-to-end" }]);
	const [loopNote, setLoopNote] = useState("");
	const [finalStep, setFinalStep] = useState("");
	const [presetName, setPresetName] = useState("");
	const [selectedPreset, setSelectedPreset] = useState("");
	const [editingRole, setEditingRole] = useState<Role | null>(null);
	const roles: Role[] = [...builtins.map((id) => ({ id: `builtin:${id}`, name: t(`workflow.builtin.${id}.name`), instructions: t(`workflow.builtin.${id}.instructions`) })), ...(config.workflowRoles ?? [])];
	const client = clientForSessionHost(hostId);

	useEffect(() => {
		if (!open) return;
		let active = true;
		setLoading(true);
		setError("");
		void client.GET("/api/v1/projects/{id}", { params: { path: { id: projectId } } }).then(({ data, error: failure }) => {
			if (!active) return;
			if (failure) setError(t("workflow.loadFailed"));
			else if ("config" in data.project) {
				setConfig(data.project.config ?? {});
				setRevision(data.project.configRevision ?? "");
			} else {
				setError(t("workflow.loadFailed"));
			}
		}).catch(() => { if (active) setError(t("workflow.loadFailed")); }).finally(() => { if (active) setLoading(false); });
		return () => { active = false; };
	}, [open, projectId, hostId, t]);

	const persist = async (next: Config): Promise<boolean> => {
		setBusy(true);
		setError("");
		try {
			const { data, error: failure } = await client.PUT("/api/v1/projects/{id}/config", {
				params: { path: { id: projectId } }, body: { config: next, baseRevision: revision },
			});
			if (failure) throw failure;
			setConfig(data.project.config ?? next);
			setRevision(data.project.configRevision ?? "");
			void queryClient.invalidateQueries({ queryKey: hostId ? ["project-config", hostId, projectId] : ["project-config", projectId] });
			return true;
		} catch {
			setError(t("workflow.saveFailed"));
			return false;
		} finally { setBusy(false); }
	};

	const saveRole = async () => {
		if (!editingRole?.name.trim() || !editingRole.instructions.trim()) return;
		const role = { ...editingRole, name: editingRole.name.trim(), instructions: editingRole.instructions.trim() };
		if (await persist({ ...config, workflowRoles: [...(config.workflowRoles ?? []).filter((item) => item.id !== role.id), role] })) setEditingRole(null);
	};
	const savePreset = async () => {
		if (!presetName.trim() || !steps.length) return;
		const preset: Preset = { id: selectedPreset || crypto.randomUUID(), name: presetName.trim(), steps, loopNote, finalStep };
		if (await persist({ ...config, workflowPresets: [...(config.workflowPresets ?? []).filter((item) => item.id !== preset.id), preset] })) setSelectedPreset(preset.id);
	};
	const deletePreset = async () => {
		if (!selectedPreset) return;
		if (await persist({ ...config, workflowPresets: (config.workflowPresets ?? []).filter((item) => item.id !== selectedPreset) })) {
			setSelectedPreset("");
		}
	};
	const deleteRole = async (roleId: string) => {
		const removedSelectedPreset = config.workflowPresets?.some((item) => item.id === selectedPreset && item.steps.some((step) => step.roleId === roleId));
		const nextPresets = (config.workflowPresets ?? []).filter((item) => !item.steps.some((step) => step.roleId === roleId));
		if (await persist({ ...config, workflowRoles: (config.workflowRoles ?? []).filter((item) => item.id !== roleId), workflowPresets: nextPresets })) {
			setSteps((current) => current.filter((step) => step.roleId !== roleId));
			if (removedSelectedPreset) setSelectedPreset("");
		}
	};
	const launch = async () => {
		if (!goal.trim() || !steps.length || !sessionId) return;
		setBusy(true);
		setError("");
		try {
			const { error: failure } = await client.POST("/api/v1/sessions/{sessionId}/conversation/messages", {
				params: { path: { sessionId } },
				body: { text: compileWorkflowPrompt(goal, steps, roles, loopNote, finalStep), clientMessageId: crypto.randomUUID() },
			});
			if (failure) throw failure;
			void queryClient.invalidateQueries({ queryKey: conversationQueryKey(sessionId, hostId) });
			onOpenChange(false);
		} catch { setError(t("workflow.launchFailed")); }
		finally { setBusy(false); }
	};
	const updateStep = (index: number, update: Partial<Step>) => setSteps((current) => current.map((step, i) => i === index ? { ...step, ...update } : step));
	const choosePreset = (id: string) => {
		if (id === "new") {
			setSelectedPreset("");
			setPresetName("");
			setSteps([]);
			setLoopNote("");
			setFinalStep("");
			return;
		}
		setSelectedPreset(id);
		const preset = config.workflowPresets?.find((item) => item.id === id);
		if (!preset) return;
		setPresetName(preset.name);
		setSteps(preset.steps);
		setLoopNote(preset.loopNote ?? "");
		setFinalStep(preset.finalStep ?? "");
	};
	return <Dialog open={open} onOpenChange={onOpenChange}>
		<DialogContent showCloseButton={false} className="w-dialog-xl max-h-screen overflow-y-auto">
			<DialogTitle>{t("workflow.title")}</DialogTitle>
			<DialogDescription>{t("workflow.description")}</DialogDescription>
			{loading ? <p role="status">{t("workflow.loading")}</p> : <div className="flex flex-col gap-4">
				<div className="flex flex-wrap items-end gap-2">
					<div className="min-w-40 flex-1"><Label>{t("workflow.preset")}</Label><Select value={selectedPreset || "new"} onValueChange={choosePreset}><SelectTrigger className="w-full"><SelectValue /></SelectTrigger><SelectContent><SelectItem value="new">{t("workflow.newWorkflow")}</SelectItem>{config.workflowPresets?.map((preset) => <SelectItem key={preset.id} value={preset.id}>{preset.name}</SelectItem>)}</SelectContent></Select></div>
				<Button variant="secondary" disabled={!selectedPreset || busy} onClick={() => void deletePreset()}>{t("workflow.deletePreset")}</Button>
				<Button variant="secondary" onClick={() => { setSelectedPreset(""); setPresetName(""); setSteps([]); setLoopNote(""); setFinalStep(""); }}>{t("workflow.newWorkflow")}</Button>
				</div>
				<div><Label htmlFor="workflow-goal">{t("workflow.goal")}</Label><Textarea id="workflow-goal" value={goal} onChange={(event) => setGoal(event.target.value)} /></div>
				<div className="flex items-center justify-between"><Label>{t("workflow.steps")}</Label><Button variant="secondary" onClick={() => setSteps((current) => [...current, { roleId: "builtin:feature" }])}>{t("workflow.addStep")}</Button></div>
				{steps.map((step, index) => <div key={index} className="flex flex-wrap items-end gap-2 rounded-md border border-border p-2">
					<div className="min-w-40 flex-1"><Label>{t("workflow.role")}</Label><Select value={step.roleId} onValueChange={(roleId) => updateStep(index, { roleId })}><SelectTrigger className="w-full"><SelectValue /></SelectTrigger><SelectContent>{roles.map((role) => <SelectItem key={role.id} value={role.id}>{role.name}</SelectItem>)}</SelectContent></Select></div>
					<div className="w-32"><Label>{t("workflow.harness")}</Label><Select value={step.harness || "default"} onValueChange={(value) => updateStep(index, { harness: value === "default" ? "" : value })}><SelectTrigger className="w-full"><SelectValue /></SelectTrigger><SelectContent><SelectItem value="default">{roles.find((role) => role.id === step.roleId)?.harness || t("workflow.default")}</SelectItem>{AGENT_OPTIONS.map((agent) => <SelectItem key={agent} value={agent}>{agentLabel(agent)}</SelectItem>)}</SelectContent></Select></div>
					<div className="w-32"><Label>{t("workflow.model")}</Label><Input value={step.model ?? ""} onChange={(event) => updateStep(index, { model: event.target.value })} placeholder={roles.find((role) => role.id === step.roleId)?.model || t("workflow.default")} /></div>
					<Button variant="secondary" disabled={index === 0} onClick={() => setSteps((current) => { const copy = [...current]; [copy[index - 1], copy[index]] = [copy[index]!, copy[index - 1]!]; return copy; })}>{t("workflow.up")}</Button>
					<Button variant="secondary" onClick={() => setSteps((current) => current.filter((_, i) => i !== index))}>{t("workflow.remove")}</Button>
				</div>)}
				<div className="grid grid-cols-2 gap-2"><div><Label htmlFor="workflow-loop">{t("workflow.loopNote")}</Label><Input id="workflow-loop" value={loopNote} onChange={(event) => setLoopNote(event.target.value)} /></div><div><Label htmlFor="workflow-final">{t("workflow.finalStep")}</Label><Input id="workflow-final" value={finalStep} onChange={(event) => setFinalStep(event.target.value)} /></div></div>
				<div className="flex items-end gap-2"><div className="flex-1"><Label htmlFor="workflow-name">{t("workflow.presetName")}</Label><Input id="workflow-name" value={presetName} onChange={(event) => setPresetName(event.target.value)} /></div><Button variant="secondary" disabled={!presetName.trim() || !steps.length || busy} onClick={() => void savePreset()}>{t("workflow.savePreset")}</Button></div>
				<div className="flex items-center justify-between"><Label>{t("workflow.customRoles")}</Label><Button variant="secondary" onClick={() => setEditingRole({ id: crypto.randomUUID(), name: "", instructions: "" })}>{t("workflow.addRole")}</Button></div>
				{config.workflowRoles?.map((role) => <div key={role.id} className="flex items-center justify-between gap-2"><span>{role.name}</span><div className="flex gap-2"><Button variant="secondary" onClick={() => setEditingRole(role)}>{t("workflow.edit")}</Button><Button variant="secondary" disabled={busy} onClick={() => void deleteRole(role.id)}>{t("workflow.delete")}</Button></div></div>)}
				{editingRole && <div className="flex flex-col gap-2 rounded-md border border-border p-3"><div><Label htmlFor="workflow-role-name">{t("workflow.roleName")}</Label><Input id="workflow-role-name" value={editingRole.name} onChange={(event) => setEditingRole({ ...editingRole, name: event.target.value })} /></div><div><Label htmlFor="workflow-role-instructions">{t("workflow.instructions")}</Label><Textarea id="workflow-role-instructions" value={editingRole.instructions} onChange={(event) => setEditingRole({ ...editingRole, instructions: event.target.value })} /></div><div className="grid grid-cols-2 gap-2"><div><Label>{t("workflow.harness")}</Label><Select value={editingRole.harness || "default"} onValueChange={(value) => setEditingRole({ ...editingRole, harness: value === "default" ? "" : value })}><SelectTrigger className="w-full"><SelectValue /></SelectTrigger><SelectContent><SelectItem value="default">{t("workflow.default")}</SelectItem>{AGENT_OPTIONS.map((agent) => <SelectItem key={agent} value={agent}>{agentLabel(agent)}</SelectItem>)}</SelectContent></Select></div><div><Label htmlFor="workflow-role-model">{t("workflow.model")}</Label><Input id="workflow-role-model" value={editingRole.model ?? ""} onChange={(event) => setEditingRole({ ...editingRole, model: event.target.value })} /></div></div><div className="flex gap-2"><Button variant="secondary" onClick={() => setEditingRole(null)}>{t("workflow.cancel")}</Button><Button disabled={busy || !editingRole.name.trim() || !editingRole.instructions.trim()} onClick={() => void saveRole()}>{t("workflow.saveRole")}</Button></div></div>}
				{error && <p role="alert" className="text-sm text-destructive">{error}</p>}
				<div className="flex justify-end gap-2"><Button variant="secondary" onClick={() => onOpenChange(false)}>{t("workflow.cancel")}</Button><Button disabled={busy || !goal.trim() || !steps.length || !sessionId} onClick={() => void launch()}>{t("workflow.launch")}</Button></div>
			</div>}
		</DialogContent>
	</Dialog>;
}
