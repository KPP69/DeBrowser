import { useEffect, useMemo, useRef, useState } from "react";
import { FolderOpen } from "lucide-react";
import { Modal, ModalFooter } from "../Modal";
import ProxyNodePicker from "../ProxyNodePicker";
import { Button } from "../ui";
import { inputCls, labelCls } from "../../lib/uiStyles";
import ProfileFileField from "./ProfileFileField";
import { ACTIVE_STATUSES, kernelOptionLabels } from "../../pages/instancesLogic";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";
import type { BindingView, BrowserView, NodeTestResultView, NodeView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";

export interface FormState {
  id?: string;
  name: string;
  browserId: string;
  profileMode: string;
  profileName: string;
  proxyNodeId: string;
}

export const EMPTY_FORM: FormState = {
  name: "",
  browserId: "",
  profileMode: "default",
  profileName: "",
  proxyNodeId: "",
};

export interface InstanceFormDialogProps {
  editing: Instance | null;
  initial: FormState;
  browsers: BrowserView[];
  browsersLoaded: boolean;
  browsersError: string | null;
  proxyNodes: NodeView[];
  proxyBindings: BindingView[];
  proxyTestResults?: Record<string, NodeTestResultView>;
  busy: boolean;
  quickAddBusy?: boolean;
  pickerBusy: boolean;
  profileNote: string | null;
  appliedProfileName: string | null;
  onAppliedProfileName: () => void;
  onOpenProfilePicker: (currentProfileName: string) => void;
  onClearProfileNote: () => void;
  onQuickAddKernel?: () => Promise<BrowserView | null>;
  onNavigate: (page: "kernels" | "proxyconfig") => void;
  onClose: () => void;
  onCancel: () => void;
  onSubmit: (values: FormState) => Promise<void>;
}

export default function InstanceFormDialog({
  editing,
  initial,
  browsers,
  browsersLoaded,
  browsersError,
  proxyNodes,
  proxyBindings,
  proxyTestResults,
  busy,
  quickAddBusy = false,
  pickerBusy,
  profileNote,
  appliedProfileName,
  onAppliedProfileName,
  onOpenProfilePicker,
  onClearProfileNote,
  onQuickAddKernel,
  onNavigate,
  onClose,
  onCancel,
  onSubmit,
}: InstanceFormDialogProps) {
  const [name, setName] = useState(initial.name);
  const [browserId, setBrowserId] = useState(initial.browserId);
  const [profileMode, setProfileMode] = useState(initial.profileMode);
  const [profileName, setProfileName] = useState(initial.profileName);
  const [proxyNodeId, setProxyNodeId] = useState(initial.proxyNodeId);
  const [nameTouched, setNameTouched] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const onAppliedProfileNameRef = useRef(onAppliedProfileName);
  onAppliedProfileNameRef.current = onAppliedProfileName;

  const prevInitialKeyRef = useRef(`${initial.id}|${initial.profileMode}|${initial.profileName}`);
  useEffect(() => {
    const key = `${initial.id}|${initial.profileMode}|${initial.profileName}`;
    if (initial.id && key !== prevInitialKeyRef.current) {
      setProfileMode(initial.profileMode);
      setProfileName(initial.profileName);
    }
    prevInitialKeyRef.current = key;
  }, [initial.id, initial.profileMode, initial.profileName]);

  useEffect(() => {
    if (appliedProfileName !== null) {
      setProfileName(appliedProfileName);
      onAppliedProfileNameRef.current();
    }
  }, [appliedProfileName]);

  const kernelLabels = useMemo(() => kernelOptionLabels(browsers), [browsers]);
  const editingRunning = editing ? ACTIVE_STATUSES.has(editing.status) : false;
  const editingUnknown = editing?.status === "unknown";
  const changingKernel = Boolean(editing && !editingRunning && browserId !== "" && browserId !== initial.browserId);

  const handleQuickAdd = async () => {
    if (!onQuickAddKernel || busy || quickAddBusy) return;
    const added = await onQuickAddKernel();
    if (added) {
      setBrowserId(added.id);
      setError(null);
    }
  };

  const submit = async () => {
    if (busy || quickAddBusy) return;
    const err = !name.trim()
      ? "实例名称不能为空。"
      : !browsersLoaded
        ? "内核列表尚未加载完成，无法保存。请等待加载完成或重新加载页面。"
        : !editing && !browserId
          ? "请选择实例内核。"
          : !editing && profileMode === "existing" && !profileName
            ? "请选择实例文件。"
            : editing && profileMode === "swap" && !profileName
              ? "请选择要更换的实例文件。"
              : null;
    if (err) {
      if (!name.trim()) setNameTouched(true);
      setError(err);
      return;
    }
    setError(null);
    await onSubmit({ id: initial.id, name, browserId, profileMode, profileName, proxyNodeId });
  };

  const editingBinding = editing ? proxyBindings.find((b) => b.instanceId === editing.id) : undefined;
  const currentProxyId = editingBinding?.nodeId ?? "";
  const canHotSwitchProxy = Boolean(editingBinding && editingBinding.listenPort > 0 && editingBinding.nodeId !== "");
  const proxyLocked = editingRunning && !canHotSwitchProxy;
  const proxyHint = editingRunning && editing
    ? proxyLocked
      ? (editingUnknown ? "当前实例运行状态无法确认，暂不能新建代理绑定。" : "实例运行中不能新建代理绑定，请先关闭实例。")
      : proxyNodeId !== currentProxyId && proxyNodeId
        ? "运行中更换节点立即生效（对新连接生效，端口不变）。"
        : "运行中可热切其他代理节点（对新连接生效），如需取消代理绑定请先关闭实例。"
    : null;

  const formLocked = busy || quickAddBusy;

  return (
    <Modal
      open
      busy={formLocked}
      title={editing ? "编辑实例" : "新建实例"}
      onClose={onClose}
      onSubmit={() => { if (!formLocked) void submit(); }}
      footer={<ModalFooter cancelDisabled={formLocked} submitDisabled={formLocked} submitLabel="保存" onCancel={onCancel} onSubmit={() => void submit()} />}
    >
      <div className="space-y-3">
        <div>
          <label className={labelCls}>实例名称</label>
          <input className={inputCls} value={name} disabled={formLocked} onBlur={() => setNameTouched(true)} onChange={(e) => setName(e.target.value)} placeholder="例如：工作号" />
          {nameTouched && !name.trim() && <p className="mt-1 text-xs text-(--danger)">实例名称不能为空</p>}
        </div>
        <div>
          <label className={labelCls}>实例内核{editing ? "" : "（必选）"}</label>
          <div className="flex items-center gap-2">
            <select className={inputCls} value={browserId} disabled={formLocked || !browsersLoaded || editingRunning} onChange={(e) => setBrowserId(e.target.value)}>
              <option value="">{editing ? "不选择内核" : "请选择内核"}</option>
              {browsers.map((b) => <option key={b.id} value={b.id}>{kernelLabels.get(b.id) ?? b.name}</option>)}
            </select>
            {onQuickAddKernel && !editingRunning && (
              <Button
                type="button"
                variant="secondary"
                size="md"
                className="shrink-0"
                loading={quickAddBusy}
                disabled={formLocked || !browsersLoaded}
                onClick={() => void handleQuickAdd()}
              >
                {!quickAddBusy && <FolderOpen size={14} />}
                选择浏览器文件
              </Button>
            )}
          </div>
          {editingRunning && (
            <p className="mt-1 text-xs text-(--text-faint)">
              {editingUnknown ? "当前实例运行状态无法确认，暂不能更换内核。" : "实例运行中不能更换内核，请先关闭实例。"}
            </p>
          )}
          {changingKernel && (
            <p className="mt-1.5 rounded-md bg-(--warn-bg) px-2.5 py-1.5 text-xs leading-relaxed text-(--warn)">
              更换内核（尤其是不同品牌或更低版本）可能导致登录状态、扩展或配置不兼容，建议先备份实例目录。
            </p>
          )}
          {browsersError ? (
            <p className="mt-1 text-xs text-(--danger)">内核列表加载失败：{browsersError}</p>
          ) : !browsersLoaded ? (
            <p className="mt-1 text-xs text-(--text-faint)">内核列表加载中…</p>
          ) : browsers.length === 0 ? (
            <p className="mt-1 text-xs text-(--text-faint)">
              尚未登记任何浏览器内核，可直接点击右侧「选择浏览器文件」，或
              <button type="button" disabled={formLocked} className="text-(--accent) underline underline-offset-2 disabled:opacity-40 disabled:cursor-not-allowed" onClick={() => onNavigate("kernels")}>
                前往「浏览器内核」页面添加
              </button>
            </p>
          ) : null}
          {editing && editing.kernelId !== "" && !browsers.some((b) => b.id === editing.kernelId) ? (
            <p className="mt-1 text-xs text-(--text-faint)">原关联的内核登记已不存在，当前按未关联处理；保存后将清除原关联。</p>
          ) : editing && editing.kernelId === "" && (editing.kernelName || editing.kernelVersion) ? (
            <p className="mt-1 text-xs text-(--text-faint)">
              该实例保存有历史内核记录：{editing.kernelName}{editing.kernelVersion ? ` ${editing.kernelVersion}` : ""}（未关联登记内核）。不选择内核时此记录会保留；选择上方内核后将改为关联该登记。
            </p>
          ) : null}
        </div>
        <div>
          <label className={labelCls}>代理节点</label>
          <ProxyNodePicker nodes={proxyNodes} value={proxyNodeId} disabled={formLocked || proxyLocked} allowClear={!editingRunning} disabledTitle={proxyLocked ? (editingUnknown ? "当前实例运行状态无法确认，暂不能新建代理绑定" : "实例运行中不能新建代理绑定，请先关闭实例") : undefined} testResults={proxyTestResults} onChange={setProxyNodeId} ariaLabel="代理节点" />
          {proxyHint && <p className="mt-1 text-xs text-(--text-faint)">{proxyHint}</p>}
          {proxyNodes.length === 0 && (
            <p className="mt-1 text-xs text-(--text-faint)">
              尚未导入任何代理节点。
              <button type="button" disabled={formLocked} className="text-(--accent) underline underline-offset-2 disabled:opacity-40 disabled:cursor-not-allowed" onClick={() => onNavigate("proxyconfig")}>
                前往「代理配置」页面添加
              </button>
            </p>
          )}
        </div>
        <ProfileFileField
          editing={editing}
          profileMode={profileMode}
          profileName={profileName}
          pickerBusy={pickerBusy}
          disabled={formLocked}
          profileNote={profileNote}
          onModeChange={(mode, nextName) => { setProfileMode(mode); setProfileName(nextName); onClearProfileNote(); }}
          onProfileNameChange={setProfileName}
          onOpenProfilePicker={onOpenProfilePicker}
        />
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}
