// 批量 / 多实例操作的结果分类：把真实执行计数统一映射为
// 通知类型，保证用户看到的结果与实际执行一致。
//
// 规则（全局统一）：
// - 全部成功 → success
// - 部分成功，或失败与跳过并存 → warning
// - 全部失败（无成功且无跳过） → error
// - 全部跳过、没有实际执行 → info
// - 没有任何项目 → null（不产生通知）
import type { NotificationKind } from "./notifications.ts";

/** 按成功 / 失败 / 跳过计数分类。total 为 0 时返回 null。 */
export function classifyCounts(
  success: number,
  failed: number,
  skipped: number,
): NotificationKind | null {
  const total = success + failed + skipped;
  if (total <= 0) return null;
  if (failed === 0) return success > 0 ? "success" : "info";
  if (success === 0 && skipped === 0) return "error";
  return "warning";
}

/**
 * 书签同步结果分类：必须同时看实例与书签两个口径——
 * 实例成功但书签写入失败（failedBookmarks > 0）不是成功。
 * 成功口径 = 成功实例数 + 新增书签数；失败口径 = 失败
 * 实例数 + 失败书签数；跳过口径 = 跳过实例数 + 跳过书签数。
 * 三者皆为 0 时返回 null，不产生通知。
 */
export function classifySyncResult(r: {
  successInstances: number;
  failedInstances: number;
  skippedInstances: number;
  addedBookmarks: number;
  skippedBookmarks: number;
  failedBookmarks: number;
}): NotificationKind | null {
  return classifyCounts(
    r.successInstances + r.addedBookmarks,
    r.failedInstances + r.failedBookmarks,
    r.skippedInstances + r.skippedBookmarks,
  );
}

/**
 * 书签聚合应用（编辑 / 删除）结果分类：updatedInstances 与
 * affectedNodes 是成功口径，failedInstances 与 failedNodes
 * 是失败口径，skippedInstances 是跳过口径。三者皆为 0
 * （没有执行任何项目）时返回 null，不产生通知。
 */
export function classifyApplyResult(r: {
  updatedInstances: number;
  failedInstances: number;
  skippedInstances: number;
  affectedNodes: number;
  failedNodes: number;
}): NotificationKind | null {
  return classifyCounts(
    r.updatedInstances + r.affectedNodes,
    r.failedInstances + r.failedNodes,
    r.skippedInstances,
  );
}
