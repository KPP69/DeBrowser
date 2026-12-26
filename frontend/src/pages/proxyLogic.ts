// Pure control/display logic for ProxyConfigPage, kept apart from the
// React component so it is unit-testable without DOM dependencies.
import type { StatusTone } from "../components/ui/StatusBadge";

export interface CoreStatusLike {
  running: boolean;
  starting?: boolean;
  version: string;
  message: string;
}

export interface CoreToggleMeta {
  isStop: boolean;
  buttonLabel: string;
  action: "proxy.core_start" | "proxy.core_stop";
  successMessage: string;
  errorPrefix: string;
}

export function isCoreStarting(
  status: CoreStatusLike | null,
  localStarting: boolean,
): boolean {
  return localStarting || Boolean(status?.starting);
}

export function coreToggleMeta(
  status: CoreStatusLike | null,
  localStarting: boolean,
): CoreToggleMeta {
  const starting = isCoreStarting(status, localStarting);
  if (starting) {
    return {
      isStop: true,
      buttonLabel: "取消启动",
      action: "proxy.core_stop",
      successMessage: "已取消启动代理核心",
      errorPrefix: "取消启动代理核心失败：",
    };
  }
  if (status?.running) {
    return {
      isStop: true,
      buttonLabel: "关闭",
      action: "proxy.core_stop",
      successMessage: "代理核心已关闭",
      errorPrefix: "关闭代理核心失败：",
    };
  }
  return {
    isStop: false,
    buttonLabel: "启动",
    action: "proxy.core_start",
    successMessage: "代理核心已启动",
    errorPrefix: "启动代理核心失败：",
  };
}

export function isCoreToggleDisabled(
  busy: string | null,
  status: CoreStatusLike | null,
  localStarting: boolean,
  localStopping: boolean,
): boolean {
  if (!status) return true;
  const starting = isCoreStarting(status, localStarting);
  if (starting) {
    // Allow cancelling an in-flight StartCore once; prevent double clicks.
    return localStopping || (busy !== null && busy !== "core");
  }
  return busy !== null;
}

export function describeCoreStatus(
  status: CoreStatusLike | null,
  localStarting: boolean,
  restarting = false,
): { summary: string; errorMessage: string } {
  if (restarting) {
    return { summary: "代理核心正在重启中…", errorMessage: "" };
  }
  if (status === null) {
    return { summary: "正在读取核心状态…", errorMessage: "" };
  }
  if (isCoreStarting(status, localStarting)) {
    return { summary: "代理核心正在启动中…", errorMessage: "" };
  }
  if (status.running) {
    return {
      summary: `代理核心运行中（Mihomo ${status.version}）`,
      errorMessage: status.message,
    };
  }
  return {
    summary: "代理核心未启动",
    errorMessage: status.message,
  };
}

export function coreStatusTone(
  status: CoreStatusLike | null,
  localStarting: boolean,
  restarting = false,
): StatusTone {
  if (restarting || isCoreStarting(status, localStarting)) return "accent";
  if (status?.running) return "ok";
  if (status && status.message) return "danger";
  return "neutral";
}

export type ProxySourcesDotTone = "ok" | "danger" | "empty";

export function proxySourcesDotTone(
  sources: readonly { id: string; nodeCount: number }[],
  failedIds: ReadonlySet<string>,
): ProxySourcesDotTone {
  if (sources.length === 0) return "empty";
  for (const src of sources) {
    if (src.nodeCount === 0 || failedIds.has(src.id)) return "danger";
  }
  return "ok";
}
