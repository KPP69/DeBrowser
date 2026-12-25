import {
  DataService,
  type ClientEventInput,
} from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import { errText } from "./errors";
import { notifyError, notifySuccess } from "../stores/useNotificationStore";

/**
 * 统一记录的前端接入：每次用户操作生成一个 operation_id，
 * 随业务调用一起传给后端，使前端请求、后端步骤、执行结果与
 * 用户看到的提示共用同一个关联 ID。记录类调用一律静默失败——
 * 记录系统的问题不能影响正常业务操作。
 */
export function newOperationId(): string {
  const c = globalThis.crypto as Crypto | undefined;
  if (c && typeof c.randomUUID === "function") {
    return c.randomUUID();
  }
  return `op-${Date.now().toString(36)}-${Math.floor(Math.random() * 1e9).toString(36)}`;
}

function send(input: ClientEventInput): void {
  DataService.RecordClientEvent(input).catch(() => {
    // 记录失败不打扰用户，也不影响业务。
  });
}

/** 记录一次操作在界面上的最终反馈（用户实际看到的提示）。 */
export function recordOperationFeedback(
  operationId: string,
  ok: boolean,
  userMessage: string,
  module: string,
  action: string,
): void {
  send({
    category: "operation",
    eventType: "client_result",
    module,
    action,
    targetType: "",
    targetId: "",
    operationId,
    status: ok ? "success" : "failed",
    userMessage,
    metadata: {},
  });
}

/** 记录页面打开/离开（运行记录）。 */
export function recordPageNavigation(action: "打开页面" | "离开页面", page: string): void {
  send({
    category: "runtime",
    eventType: "client",
    module: "界面",
    action,
    targetType: "page",
    targetId: page,
    operationId: "",
    status: "info",
    userMessage: "",
    metadata: { page },
  });
}

export interface OperationOutcome {
  ok: boolean;
  message: string;
  /** 调用方已自行弹出通知时设为 true，避免重复弹窗。 */
  notified?: boolean;
}

export interface RunOperationOptions {
  module: string;
  action: string;
  successMessage?: string;
  errorPrefix?: string;
  ignoreError?: string;
  /** 仅异步/批量结果设为 true 以弹出顶栏提示；默认 false（普通成功静默进入通知台）。 */
  important?: boolean;
  recordVoid?: boolean;
  onStart?: () => void;
  onSuccess?: () => Promise<void> | void;
  onFinally?: () => Promise<void> | void;
}

/** 统一执行带 operationId、通知反馈与操作记录的用户操作。 */
export async function runOperation(
  opts: RunOperationOptions,
  fn: (opId: string) => Promise<string | OperationOutcome | void>,
): Promise<boolean> {
  let opId = "";
  const important = Boolean(opts.important);
  try {
    opts.onStart?.();
    opId = newOperationId();
    const result = await fn(opId);
    if (typeof result === "string") {
      notifySuccess(result, { operationId: opId, important });
      recordOperationFeedback(opId, true, result, opts.module, opts.action);
      await opts.onSuccess?.();
    } else if (result && typeof result === "object") {
      if (!result.notified) {
        if (result.ok) notifySuccess(result.message, { operationId: opId, important });
        else notifyError(result.message, { operationId: opId, important: true });
      }
      recordOperationFeedback(opId, result.ok, result.message, opts.module, opts.action);
      if (result.ok) await opts.onSuccess?.();
      return result.ok;
    } else if (opts.successMessage) {
      notifySuccess(opts.successMessage, { operationId: opId, important });
      recordOperationFeedback(opId, true, opts.successMessage, opts.module, opts.action);
      await opts.onSuccess?.();
    } else if (opts.recordVoid) {
      recordOperationFeedback(opId, true, `${opts.action}完成`, opts.module, opts.action);
    }
    return true;
  } catch (err) {
    const raw = errText(err);
    if (!opts.ignoreError || raw !== opts.ignoreError) {
      const message = opts.errorPrefix ? `${opts.errorPrefix}${raw}` : raw;
      notifyError(message, { operationId: opId, important: true });
      recordOperationFeedback(opId, false, message, opts.module, opts.action);
    }
    return false;
  } finally {
    await opts.onFinally?.();
  }
}
