/** @jsxRuntime automatic */
import { useState } from "react";
import { Loader2 } from "lucide-react";
import { Modal } from "../Modal";
import { btnPrimary, btnSecondary, inputCls, labelCls, modeButtonCls, modeGroupCls } from "../../lib/uiStyles";
import { errText } from "../../lib/errors";

export type AddSourceTab = "subscription" | "file";

export interface AddSourceDialogProps {
  open: boolean;
  busy: boolean;
  submitting: boolean;
  onClose: () => void;
  onSubmit: (tab: AddSourceTab, name: string, url: string) => Promise<void>;
}

const TABS: [AddSourceTab, string][] = [["subscription", "添加订阅"], ["file", "本地添加"]];

export default function AddSourceDialog({ open, busy, submitting, onClose, onSubmit }: AddSourceDialogProps) {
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
      onClose={() => { if (!busy) onClose(); }}
      onSubmit={() => { if (!busy) void submit(); }}
      footer={
        <>
          <button type="button" className={btnSecondary} disabled={busy} onClick={onClose}>取消</button>
          <button type="button" className={btnPrimary} disabled={busy} onClick={() => void submit()}>
            {submitting ? <Loader2 size={15} className="animate-spin" /> : null} 添加
          </button>
        </>
      }
    >
      <div className={modeGroupCls}>
        {TABS.map(([t, label]) => (
          <button key={t} type="button" className={modeButtonCls(tab === t)} onClick={() => { setTab(t); setError(null); }}>
            {label}
          </button>
        ))}
      </div>
      <div className="mt-4 space-y-3">
        <div>
          <label className={labelCls}>名称</label>
          <input className={inputCls} value={name} onChange={(e) => setName(e.target.value)} placeholder="例如：我的订阅" />
        </div>
        {tab === "subscription" ? (
          <div>
            <label className={labelCls}>订阅地址</label>
            <input className={inputCls} value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://…" />
          </div>
        ) : (
          <p className="text-sm text-(--text-dim)">点击「添加」后将打开系统文件选择窗口，请选择 Clash/Mihomo 的 YAML 配置文件。</p>
        )}
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}
