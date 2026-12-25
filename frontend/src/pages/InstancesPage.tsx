import { useEffect, useState } from "react";
import { InstanceService, ProxyService } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Instance } from "../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { useAppStore } from "../stores/useAppStore";
import { useInstancesData } from "../hooks/useInstancesData";
import { useKeyedAction } from "../hooks/useAsyncAction";
import { useProfilePicker } from "../hooks/useProfilePicker";
import { notifyError, notifySuccess, notifyWarning } from "../stores/useNotificationStore";
import { notifyBatchResult } from "../lib/batchNotifications";
import { newOperationId, recordOperationFeedback } from "../lib/operations";
import { errText } from "../lib/errors";
import { toggleSet } from "../lib/seqGuard";
import {
  BATCH_OP_ACTION,
  BATCH_VERB,
  MAX_BATCH_CREATE,
  planBatch,
  planBatchCreate,
  profileFolderOf,
  pruneSelection,
  summarizeBatchSelection,
  type BatchAction,
  type BatchPlanItem,
} from "./instancesLogic";
import DeleteDialogs from "../components/instances/DeleteDialogs";
import BatchCreateDialog, { type BatchCreateState } from "../components/instances/BatchCreateDialog";
import InstanceTable from "../components/instances/InstanceTable";
import InstancesToolbar from "../components/instances/InstancesToolbar";
import ProfilePickerDialog from "../components/instances/ProfilePickerDialog";
import InstanceFormDialog, { EMPTY_FORM, type FormState } from "../components/instances/InstanceFormDialog";
import { AlertBanner, Button, PageShell } from "../components/ui";

type PendingDelete = { instance: Instance; withProfile: boolean } | null;

// 浏览器实例管理：单实例与批量启动/关闭/删除/创建，每个实例独立绑定一个 Profile 目录。
export default function InstancesPage() {
  const setPage = useAppStore((state) => state.setPage);
  const {
    instances,
    instancesError,
    displayInstances,
    browsers,
    kernelLabels,
    browsersLoaded,
    browsersError,
    proxyNodes,
    proxyBindings,
    proxyError,
    loading,
    pollPaused,
    load,
    refresh,
    refreshInstances,
    resumePolling,
  } = useInstancesData();
  const [editing, setEditing] = useState<Instance | null>(null);
  const [formOpen, setFormOpen] = useState(false);
  const [formInitial, setFormInitial] = useState<FormState>(EMPTY_FORM);
  const [pendingDelete, setPendingDelete] = useState<PendingDelete>(null);
  const { pageLock, actingIds, isPageLocked, isRowActing, runPageLock, runRowAction } = useKeyedAction();
  const busy = pageLock === "form" || pageLock === "delete";
  const batchBusy = pageLock === "batch";
  const batchCreateBusy = pageLock === "batchCreate";
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [batchProgress, setBatchProgress] = useState<{ verb: string; done: number; total: number; current: string } | null>(null);
  const [batchDeletePlan, setBatchDeletePlan] = useState<BatchPlanItem[] | null>(null);
  const [batchCreate, setBatchCreate] = useState<BatchCreateState | null>(null);
  const [batchCreateError, setBatchCreateError] = useState<string | null>(null);
  const picker = useProfilePicker(formOpen);

  useEffect(() => {
    setSelectedIds((prev) => {
      const next = pruneSelection(prev, instances.map((i) => i.id));
      return next.size === prev.size ? prev : next;
    });
  }, [instances]);

  const closeForm = () => {
    if (isPageLocked()) return;
    setFormOpen(false);
    setEditing(null);
  };

  const openCreate = () => {
    setEditing(null);
    setFormInitial(EMPTY_FORM);
    setFormOpen(true);
    picker.setProfileNote(null);
  };

  const openEdit = (inst: Instance) => {
    setEditing(inst);
    setFormInitial({
      id: inst.id,
      name: inst.name,
      browserId: browsers.some((b) => b.id === inst.kernelId) ? inst.kernelId : "",
      profileMode: "rename",
      profileName: profileFolderOf(inst),
      proxyNodeId: proxyBindings.find((b) => b.instanceId === inst.id)?.nodeId ?? "",
    });
    setFormOpen(true);
    picker.setProfileNote(null);
  };

  const handleFormSubmit = async (values: FormState) => {
    await runPageLock(
      "form",
      async () => {
        const opId = newOperationId();
        const action = values.id ? "instance.update" : "instance.create";
        try {
          let savedId = "";
          if (values.id && editing) {
            const curFolder = profileFolderOf(editing);
            const profileAction =
              values.profileMode === "rename" && values.profileName.trim() !== curFolder
                ? "rename"
                : values.profileMode === "swap" && values.profileName
                  ? "swap"
                  : "";
            await InstanceService.UpdateInstance(opId, {
              id: values.id,
              name: values.name.trim(),
              browserId: values.browserId,
              sortOrder: editing.sortOrder,
              profileAction,
              profileName: profileAction ? values.profileName : "",
            });
            notifySuccess(`实例已更新：${values.name}`, { operationId: opId });
            recordOperationFeedback(opId, true, `实例已更新：${values.name}`, "浏览器实例", action);
            savedId = values.id;
          } else {
            const created = await InstanceService.CreateInstance(opId, {
              name: values.name.trim(),
              browserId: values.browserId,
              profileMode: values.profileMode,
              profileName: values.profileMode === "default" ? "" : values.profileName,
            });
            notifySuccess(`实例已创建：${created.name}`, { operationId: opId });
            recordOperationFeedback(opId, true, `实例已创建：${created.name}`, "浏览器实例", action);
            savedId = created.id;
          }
          const initialNodeID = values.id ? formInitial.proxyNodeId : "";
          if (savedId && values.proxyNodeId !== initialNodeID) {
            const bindOpId = newOperationId();
            try {
              if (values.proxyNodeId === "") await ProxyService.ClearBinding(bindOpId, savedId);
              else await ProxyService.SetBinding(bindOpId, savedId, values.proxyNodeId);
              recordOperationFeedback(bindOpId, true, `实例代理已更新：${values.name}`, "代理", "proxy.binding_set");
            } catch (bindErr) {
              const message = errText(bindErr);
              notifyError(`实例已保存，但代理设置失败：${message}`, { operationId: bindOpId, important: true });
              recordOperationFeedback(bindOpId, false, `实例代理设置失败：${message}`, "代理", "proxy.binding_set");
            }
          }
          setFormOpen(false);
          setEditing(null);
          await refresh();
        } catch (err) {
          const message = errText(err);
          notifyError(`保存实例失败：${message}`, { operationId: opId, important: true });
          recordOperationFeedback(opId, false, `保存实例失败：${message}`, "浏览器实例", action);
        }
      },
      { conflictRowId: values.id, onConflict: () => notifyWarning("该实例正在执行操作，请稍后再试", { important: true }) },
    );
  };

  const runAction = async (inst: Instance, kind: "start" | "stop") => {
    await runRowAction(
      inst.id,
      {
        module: "浏览器实例",
        action: kind === "start" ? "instance.start" : "instance.stop",
        errorPrefix: `${kind === "start" ? "启动" : "关闭"}实例失败：`,
        onFinally: async () => {
          await refreshInstances();
        },
      },
      async (opId) => {
        if (kind === "start") {
          await InstanceService.StartInstance(opId, inst.id);
          return `实例已启动：${inst.name}`;
        }
        await InstanceService.StopInstance(opId, inst.id);
        return `实例已关闭：${inst.name}`;
      },
    );
  };

  const confirmDelete = () => {
    if (!pendingDelete) return;
    const { instance, withProfile } = pendingDelete;
    return runPageLock(
      "delete",
      async () => {
        const opId = newOperationId();
        const action = withProfile ? "instance.delete_with_profile" : "instance.delete";
        try {
          let message: string;
          if (withProfile) {
            await InstanceService.DeleteInstanceAndProfile(opId, instance.id);
            message = `实例及其实例文件已删除：${instance.name}`;
          } else {
            await InstanceService.DeleteInstance(opId, instance.id);
            message = `实例已删除（实例文件保留）：${instance.name}`;
          }
          notifySuccess(message, { operationId: opId });
          recordOperationFeedback(opId, true, message, "浏览器实例", action);
          setPendingDelete(null);
          await refresh();
        } catch (err) {
          const message = `删除实例失败：${errText(err)}`;
          notifyError(message, { operationId: opId, important: true });
          recordOperationFeedback(opId, false, message, "浏览器实例", action);
        }
      },
      { conflictRowId: instance.id, onConflict: () => notifyWarning("该实例正在执行操作，请稍后再试", { important: true }) },
    );
  };

  const executeBatch = async (action: BatchAction, plan: BatchPlanItem[]) => {
    await runPageLock("batch", async () => {
      const batchOpId = newOperationId();
      const verb = BATCH_VERB[action];
      const okNames: string[] = [];
      const failed: { name: string; reason: string }[] = [];
      const failedIds: string[] = [];
      const skipped = plan.filter((p) => !p.run).map((p) => ({ name: p.name, reason: p.reason }));
      const items = plan.filter((p) => p.run);
      try {
        for (let i = 0; i < items.length; i++) {
          const item = items[i];
          if (isRowActing(item.id)) {
            skipped.push({ name: item.name, reason: "正在执行单行操作" });
            continue;
          }
          setBatchProgress({ verb, done: i, total: items.length, current: item.name });
          const opId = newOperationId();
          try {
            if (action === "start") await InstanceService.StartInstance(opId, item.id);
            else if (action === "stop") await InstanceService.StopInstance(opId, item.id);
            else await InstanceService.DeleteInstance(opId, item.id);
            okNames.push(item.name);
            const doneMsg = action === "delete" ? `实例已删除（实例文件保留）：${item.name}` : `实例已${verb}：${item.name}`;
            recordOperationFeedback(opId, true, doneMsg, "浏览器实例", BATCH_OP_ACTION[action]);
          } catch (err) {
            const message = errText(err);
            failed.push({ name: item.name, reason: message });
            failedIds.push(item.id);
            recordOperationFeedback(opId, false, `${verb}实例失败：${message}`, "浏览器实例", BATCH_OP_ACTION[action]);
          }
        }
        await refreshInstances();
        setSelectedIds(new Set(failedIds));
        notifyBatchResult(`批量${verb}完成`, okNames, skipped, failed, {
          operationId: batchOpId,
          module: "浏览器实例",
          action: BATCH_OP_ACTION[action],
        });
      } finally {
        setBatchProgress(null);
      }
    });
  };

  const runBatch = (action: BatchAction) => {
    const plan = planBatch(action, displayInstances.filter((i) => selectedIds.has(i.id)));
    if (action === "delete" && plan.some((p) => p.run)) {
      setBatchDeletePlan(plan);
      return;
    }
    void executeBatch(action, plan);
  };

  const submitBatchCreate = async () => {
    if (!batchCreate) return;
    if (!browsersLoaded) {
      setBatchCreateError("内核列表尚未加载完成，无法创建。请等待加载完成或重新加载页面。");
      return;
    }
    if (!batchCreate.browserId) {
      setBatchCreateError("请选择实例内核。");
      return;
    }
    await runPageLock("batchCreate", async () => {
      const batchOpId = newOperationId();
      try {
        const fresh = await InstanceService.ListInstances();
        const plan = planBatchCreate(batchCreate.prefix, Number(batchCreate.count), new Set((fresh ?? []).map((i) => i.name)));
        if (!plan.ok) {
          setBatchCreateError(plan.error);
          return;
        }
        const okNames: string[] = [];
        const failed: { name: string; reason: string }[] = [];
        for (const name of plan.names) {
          const opId = newOperationId();
          try {
            const created = await InstanceService.CreateInstance(opId, {
              name,
              browserId: batchCreate.browserId,
              profileMode: "default",
              profileName: "",
            });
            okNames.push(created.name);
            recordOperationFeedback(opId, true, `实例已创建：${created.name}`, "浏览器实例", "instance.create");
          } catch (err) {
            const message = errText(err);
            failed.push({ name, reason: message });
            recordOperationFeedback(opId, false, `创建实例失败：${message}`, "浏览器实例", "instance.create");
          }
        }
        const allFailed = okNames.length === 0 && failed.length > 0;
        if (allFailed) {
          setBatchCreateError(`批量创建失败（${failed.length} 个均未成功）：${failed[0].reason}`);
        } else {
          setBatchCreate(null);
          setBatchCreateError(null);
        }
        await refresh();
        notifyBatchResult(allFailed ? "批量创建失败" : "批量创建完成", okNames, [], failed, {
          operationId: batchOpId,
          module: "浏览器实例",
          action: "instance.batch_create",
        });
      } catch (err) {
        setBatchCreateError(errText(err));
      }
    });
  };

  const allSelected = displayInstances.length > 0 && displayInstances.every((i) => selectedIds.has(i.id));
  const selectionSummary = summarizeBatchSelection(displayInstances, selectedIds);
  const closeBatchCreate = () => { if (!isPageLocked() && !batchCreateBusy) setBatchCreate(null); };

  return (
    <PageShell variant="standard">
      <InstancesToolbar
        batchBusy={batchBusy}
        selectionSummary={selectionSummary}
        batchProgress={batchProgress}
        pollPaused={pollPaused}
        onCreate={openCreate}
        onOpenBatchCreate={() => {
          setBatchCreate({ prefix: "", count: "1", browserId: "" });
          setBatchCreateError(null);
        }}
        onRunBatch={runBatch}
        onClearSelection={() => setSelectedIds(new Set())}
        onRetryPoll={resumePolling}
      />

      {browsersError && (
        <AlertBanner
          action={
            <Button variant="secondary" size="sm" onClick={() => void load()}>
              重新加载
            </Button>
          }
        >
          内核列表加载失败：{browsersError}。保存功能已暂停，以免误清除实例的内核关联。
        </AlertBanner>
      )}

      {proxyError && (
        <AlertBanner
          tone="warn"
          action={
            <Button variant="secondary" size="sm" onClick={() => void refresh()}>
              重试
            </Button>
          }
        >
          {proxyError}。代理节点或绑定信息可能不完整。
        </AlertBanner>
      )}

      <InstanceTable
        instances={instances}
        displayInstances={displayInstances}
        loading={loading}
        instancesError={instancesError}
        onRetryLoad={() => void load()}
        selectedIds={selectedIds}
        allSelected={allSelected}
        batchBusy={batchBusy}
        browsersLoaded={browsersLoaded}
        actingIds={actingIds}
        proxyBindings={proxyBindings}
        onToggleSelected={(id, checked) => setSelectedIds((p) => toggleSet(p, id, checked))}
        onToggleSelectAll={(checked) => setSelectedIds(checked ? new Set(displayInstances.map((i) => i.id)) : new Set())}
        onRunAction={runAction}
        onEdit={openEdit}
        onDelete={(inst) => setPendingDelete({ instance: inst, withProfile: false })}
      />

      {formOpen && (
        <InstanceFormDialog
          editing={editing}
          initial={formInitial}
          browsers={browsers}
          browsersLoaded={browsersLoaded}
          browsersError={browsersError}
          proxyNodes={proxyNodes}
          proxyBindings={proxyBindings}
          busy={busy}
          pickerBusy={picker.pickerBusy}
          profileNote={picker.profileNote}
          appliedProfileName={picker.appliedProfileName}
          onAppliedProfileName={() => picker.setAppliedProfileName(null)}
          onOpenProfilePicker={(cur) => void picker.openProfilePicker(cur)}
          onClearProfileNote={() => picker.setProfileNote(null)}
          onNavigate={(page) => {
            if (isPageLocked()) return;
            setFormOpen(false);
            setEditing(null);
            setPage(page);
          }}
          onClose={closeForm}
          onCancel={closeForm}
          onSubmit={handleFormSubmit}
        />
      )}

      {picker.profilePicker && formOpen && (
        <ProfilePickerDialog
          picker={picker.profilePicker}
          onPick={(name) => picker.setProfilePicker({ ...picker.profilePicker!, picked: name })}
          onConfirm={picker.confirmProfilePicker}
          onCancel={() => picker.setProfilePicker(null)}
        />
      )}

      <DeleteDialogs
        pendingDelete={pendingDelete}
        onToggleWithProfile={() => { if (pendingDelete) setPendingDelete({ ...pendingDelete, withProfile: true }); }}
        onConfirmSingle={() => void confirmDelete()}
        onCancelSingle={() => setPendingDelete(null)}
        busy={busy}
        batchDeletePlan={batchDeletePlan}
        onConfirmBatch={(plan) => {
          setBatchDeletePlan(null);
          void executeBatch("delete", plan);
        }}
        onCancelBatch={() => setBatchDeletePlan(null)}
        batchBusy={batchBusy}
      />

      <BatchCreateDialog
        batchCreate={batchCreate}
        onChange={setBatchCreate}
        kernelOptions={browsers.map((b) => ({ id: b.id, label: kernelLabels.get(b.id) ?? b.name }))}
        browsersLoaded={browsersLoaded}
        busy={batchCreateBusy}
        error={batchCreateError}
        maxCount={MAX_BATCH_CREATE}
        onClose={closeBatchCreate}
        onCancel={closeBatchCreate}
        onSubmit={() => { if (!batchCreateBusy) void submitBatchCreate(); }}
      />
    </PageShell>
  );
}
