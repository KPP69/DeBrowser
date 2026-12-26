/** @jsxRuntime automatic */
import { useEffect, useMemo, useState } from "react";
import { Dialog, ModalFooter } from "../Modal";
import ProxyNodePicker from "../ProxyNodePicker";
import { inputCls, labelCls } from "../../lib/uiStyles";
import ProfileFileField from "./ProfileFileField";
import { kernelOptionLabels } from "../../pages/instancesLogic";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";
import type { BindingView, BrowserView, NodeView } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";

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
  busy: boolean;
  pickerBusy: boolean;
  profileNote: string | null;
  appliedProfileName: string | null;
  onAppliedProfileName: () => void;
  onOpenProfilePicker: (currentProfileName: string) => void;
  onClearProfileNote: () => void;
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
  busy,
  pickerBusy,
  profileNote,
  appliedProfileName,
  onAppliedProfileName,
  onOpenProfilePicker,
  onClearProfileNote,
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
  const [error, setError] = useState<string | null>(null);
  const [nameTouched, setNameTouched] = useState(false);

  useEffect(() => {
    if (appliedProfileName !== null) {
      setProfileName(appliedProfileName);
      onAppliedProfileName();
    }
  }, [appliedProfileName]);

  const kernelLabels = useMemo(() => kernelOptionLabels(browsers), [browsers]);
  const editingRunning = editing ? ["running", "starting", "stopping"].includes(editing.status) : false;

  const submit = async () => {
    if (busy) return;
    setNameTouched(true);
    const err = !name.trim()
      ? "实例名称不能为空。"
      : !browsersLoaded
        ? "内核列表尚未加载完成，无法保存。请等待加载完成或重新加载页面。"
        : !editing && !browserId
          ? "请选择实例内核。"
          : !editing && profileMode === "existing" && !profileName
            ? "请选择实例文件。"
            : !editing && profileMode === "custom" && !profileName.trim()
              ? "请输入自定义实例文件夹名称。"
              : editing && profileMode === "swap" && !profileName
                ? "请选择要更换的实例文件。"
                : editing && profileMode === "rename" && !profileName.trim()
                  ? "实例文件夹名称不能为空。"
                  : null;
    if (err) {
      setError(err);
      return;
    }
    setError(null);
    await onSubmit({ id: initial.id, name, browserId, profileMode, profileName, proxyNodeId });
  };

  const currentProxyId = editing ? (proxyBindings.find((b) => b.instanceId === editing.id)?.nodeId ?? "") : "";
  const proxyHint =
    editingRunning && editing && proxyNodeId !== currentProxyId
      ? currentProxyId && proxyNodeId
        ? "运行中更换节点立即生效（端口不变）。"
        : !currentProxyId && proxyNodeId
          ? "首次绑定在下次启动该实例时生效。"
          : "解绑在下次启动该实例时生效。"
      : null;

  return (
    <Dialog open onClose={onClose} onSubmit={() => { if (!busy) void submit(); }}>
      <h3 className="text-base font-semibold">{editing ? "编辑实例" : "新建实例"}</h3>
      <div className="mt-4 space-y-3">
        <div>
          <label className={labelCls}>实例名称</label>
          <input className={inputCls} value={name} onChange={(e) => { setName(e.target.value); setNameTouched(true); setError(null); }} onBlur={() => setNameTouched(true)} placeholder="例如：工作号" />
          {nameTouched && !name.trim() && <p className="mt-1 text-xs text-(--danger)">实例名称不能为空</p>}
        </div>
        <div>
          <label className={labelCls}>实例内核{editing ? "" : "（必选）"}</label>
          <select className={inputCls} value={browserId} disabled={!browsersLoaded || editingRunning} onChange={(e) => { setBrowserId(e.target.value); setError(null); }}>
            <option value="">{editing ? "不选择内核" : "请选择内核"}</option>
            {browsers.map((b) => <option key={b.id} value={b.id}>{kernelLabels.get(b.id) ?? b.name}</option>)}
          </select>
          {browsersError ? (
            <p className="mt-1 text-xs text-(--danger)">内核列表加载失败：{browsersError}</p>
          ) : !browsersLoaded ? (
            <p className="mt-1 text-xs text-(--text-faint)">内核列表加载中…</p>
          ) : browsers.length === 0 ? (
            <p className="mt-1 text-xs text-(--text-faint)">
              尚未登记任何浏览器内核。
              <button type="button" className="text-(--accent) underline underline-offset-2" onClick={() => onNavigate("kernels")}>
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
          <ProxyNodePicker nodes={proxyNodes} value={proxyNodeId} onChange={setProxyNodeId} ariaLabel="代理节点" />
          {proxyHint && <p className="mt-1 text-xs text-(--text-faint)">{proxyHint}</p>}
          {proxyNodes.length === 0 && (
            <p className="mt-1 text-xs text-(--text-faint)">
              尚未导入任何代理节点。
              <button type="button" className="text-(--accent) underline underline-offset-2" onClick={() => onNavigate("proxyconfig")}>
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
          profileNote={profileNote}
          onModeChange={(mode, nextName) => { setProfileMode(mode); setProfileName(nextName); setError(null); onClearProfileNote(); }}
          onProfileNameChange={(v) => { setProfileName(v); setError(null); }}
          onOpenProfilePicker={onOpenProfilePicker}
        />
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
      <div className="mt-5 flex justify-end gap-2">
        <ModalFooter busy={busy} submitLabel={busy ? "保存中…" : "保存"} onCancel={onCancel} onSubmit={() => void submit()} />
      </div>
    </Dialog>
  );
}
