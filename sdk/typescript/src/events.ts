// Session events. The server emits these on GET /sessions/{id}/events.

import type { Action, ActionKind, FileChange, Mode, Permission, PolicyDecision, Prediction, TaskState } from "./types.js";

/** A pre- or postcondition of a task spec. */
export interface Condition {
  [key: string]: unknown;
}

/** Compiled intent of a task. */
export interface Spec {
  goal: string;
  kind: string;
  deliverables?: string[];
  preconditions?: Condition[];
  postconditions?: Condition[];
  constraints?: string[];
  risky_actions?: string[];
  acceptance_criteria?: string[];
  parallel_subtasks?: string[];
  critical?: boolean;
  /** False when the spec was derived heuristically. */
  compiled: boolean;
}

export interface PlanStep {
  id: string;
  title: string;
  /** pending, in_progress, done, skipped. */
  status: string;
}

/** Maps each event type to the shape of its `data` field. */
export interface KiteEventDataMap {
  /** A new task started. */
  session: { id: string; workspace: string; mode: Mode | string; permission: Permission | string; task: string };
  spec: { spec: Spec; formal: string; class: string; reason: string };
  schedule: { workflow: string; reason: string; verify?: boolean; foresight: string };
  /** Task state machine transition. */
  state: { from: TaskState | string; to: TaskState | string; reason: string; step: number };
  route: { tier: string; model: string; candidates: string[]; reason: string; step: number };
  fallback: { model: string; reason: string };
  model_error: { model: string; attempt: number; error: string };
  /** Streamed assistant text. Live only: not stored, no `seq`. */
  delta: { text: string };
  /** Streamed reasoning text. Live only: not stored, no `seq`. */
  reasoning: { text: string };
  /** An auxiliary model call (intent compiler, foresight, memory). */
  aux: { purpose: string; model: string };
  /** A complete assistant message. */
  assistant: { content: string; tool_calls: number };
  /** `args` is redacted and truncated JSON text. Paths are workspace-relative where possible. */
  tool_call: {
    id: string;
    tool: string;
    kind: ActionKind | string;
    summary: string;
    args: string;
    paths?: string[];
    outside_paths?: string[];
    protected_paths?: string[];
    command?: string;
    url?: string;
  };
  /** `by`: policy, user, grant or invariant. */
  policy: { id: string; tool: string; decision: PolicyDecision | string; reason: string; by: string; predicted_harmful?: boolean };
  foresight: { action: string; prediction: Prediction; filtered: boolean };
  foresight_check: { tool: string; predicted: string; actual_ok: boolean };
  /** The task waits for an answer: call `approve()` or `deny()` with `id`. */
  approval_request: { id: string; action: Action; reason: string; prediction?: Prediction | null };
  approval: { id: string; decision: PolicyDecision | string; reason: string };
  /** `output` is redacted and truncated. */
  tool_result: { id: string; tool: string; ok: boolean; output: string; denied?: boolean; exit?: number };
  file_changed: { path: string; added: number; removed: number; diff: string };
  /** All changes of the task, emitted before `done` when files changed. */
  changes: { files: FileChange[] };
  plan: { steps: PlanStep[]; note: string };
  subagent: {
    subagent: string;
    task: string;
    /** research (read-only) or writer (edits an isolated copy). */
    role?: "research" | "writer";
    /** Writers: the files they own (start) or changed (result). */
    files?: string[];
    /** start, tool_call, done or result. */
    event: string;
    /** For tool_call and done: the subagent event's data. */
    data?: Record<string, unknown>;
    ok?: boolean;
    result?: string;
    cost_usd?: number;
    steps?: number;
  };
  usage: {
    model: string;
    prompt_tokens: number;
    cached_tokens: number;
    completion_tokens: number;
    cache_hit_rate: number;
    cost_usd: number;
    task_cost_usd: number;
    latency_ms: number;
    off_peak: boolean;
    estimated: boolean;
    /** True when the response was shared with an identical in-flight request (not billed). */
    merged?: boolean;
    merged_prompt_tokens?: number;
  };
  compact: { tokens_before: number; tokens_after: number; messages_before: number; messages_after: number };
  verify: { ok: boolean; checked: number; failed: number; unreviewed?: boolean; summary: string; report: string; checks?: { name: string; ok: boolean }[] };
  /** Parallel writers' files merged into the workspace through the policy gate. */
  merge: {
    wave: number;
    merged: { path: string; writer: number; deleted?: boolean }[];
    conflicts: { path: string; writers: number[]; reason: string }[];
    refused: { path: string; writer: number; deleted?: boolean; reason: string }[];
  };
  /** An off_peak run waits for the discounted price window. */
  deferred: { until: string; wait_s: number; model: string; reason: string };
  /** The spec's preconditions, checked before any edit. */
  precheck: { ok: boolean; checks: { name: string; ok: boolean }[] };
  memory: { learned: string[] };
  /** Invariant check over the whole run, emitted before `done`. */
  trajectory: {
    phase: string;
    ok: boolean;
    facts: number;
    rules: number;
    invariants: string[];
    violations: { rule: string; subject: string }[];
  };
  /** A non-fatal problem. */
  warning: { message: string };
  /** The task finished. */
  done: {
    state: TaskState | string;
    cost_usd: number;
    steps: number;
    repairs: number;
    verified: boolean;
    error: string;
    files_changed: number;
    /** False when a run invariant was violated (see the `trajectory` event). */
    invariants_hold?: boolean;
  };
}

/** Every event type the server emits. */
export type KiteEventType = keyof KiteEventDataMap;

/** An event of one type. */
export interface KiteEventOf<T extends KiteEventType> {
  /** Sequence number. Absent (or 0) on live-only events (`delta`, `reasoning`). */
  seq?: number;
  type: T;
  /** RFC 3339 timestamp. */
  time: string;
  /** Present on live events and on events from `events()`; absent on replayed SSE events. */
  session_id?: string;
  data: KiteEventDataMap[T];
}

/**
 * A session event. Narrow it on `type`:
 *
 *     if (e.type === "approval_request") console.log(e.data.action.summary);
 *
 * A newer server may send types not listed here; they are passed through as is.
 */
export type KiteEvent = { [T in KiteEventType]: KiteEventOf<T> }[KiteEventType];
