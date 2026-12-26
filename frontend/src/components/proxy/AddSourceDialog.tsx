/** @jsxRuntime automatic */
import { useState } from "react";
import { Modal } from "../Modal";
import { Button, SegmentedControl, type SegmentedOption } from "../ui";
import { inputCls, labelCls } from "../../lib/uiStyles";
import { errText } from "../../lib/errors";

export type AddSourceTab = "subscription" | "file";

export interface AddSourceDialogProps {
  open: boolean;
  busy: boolean;
  submitting: boolean;
  zIndex?: number;
  onClose: () => void;
  onSubmit: (tab: AddSourceTab, name: string, url: string) => Promise<void>;
}

const TAB_OPTIONS: readonly SegmentedOption<AddSourceTab>[] = [
  { value: "subscription", label: "添加订阅" },
  { value: "file", label: "本地添加" },
];

export default function AddSourceDialog({ open, busy, submitting, zIndex, onClose, onSubmit }: AddSourceDialogProps) {
  const [tab, setTab] = useState<AddSourceTab>("subscription");
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [error, setError] = useState<string | null>(null);

  const submit = async () => {
    if (busy) return;
    if (!name.trim()) { setError("请填写名称。"); return; }
    if (tab === "subscription" && !url.trim()) { setError("请填写订阅地址。"); return; }
    setError(null);
    try {
      await onSubmit(tab, name.trim(), url.trim());
    } catch (e) {
      setError(errText(e));
    }
  };

  return (
    <Modal
      open={open}
      title="添加代理配置"
      zIndex={zIndex}
      onClose={() => { if (!busy) onClose(); }}
      onSubmit={() => { if (!busy) void submit(); }}
      footer={
        <>
          <Button variant="secondary" size="md" disabled={busy} onClick={onClose}>取消</Button>
          <Button variant="primary" size="md" loading={submitting} disabled={busy} onClick={() => void submit()}>
            添加
          </Button>
        </>
      }
    >
      <SegmentedControl
        options={TAB_OPTIONS}
        value={tab}
        disabled={busy}
        onChange={(t) => { if (!busy) { setTab(t); setError(null); } }}
      />
      <div className="mt-4 space-y-3">
        <div>
          <label className={labelCls}>名称</label>
          <input className={inputCls} disabled={busy} value={name} onChange={(e) => setName(e.target.value)} placeholder="例如：我的订阅" />
        </div>
        {tab === "subscription" ? (
          <div>
            <label className={labelCls}>订阅地址</label>
            <input className={inputCls} disabled={busy} value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://…" />
          </div>
        ) : (
          <p className="text-sm text-(--text-dim)">点击「添加」后将打开系统文件选择窗口，请选择 Clash/Mihomo 的 YAML 配置文件。</p>
        )}
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}
