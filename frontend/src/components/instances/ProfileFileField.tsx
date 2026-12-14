/** @jsxRuntime automatic */
import { ChevronDown } from "lucide-react";
import { inputCls, labelCls, modeButtonCls, modeGroupCls } from "../../lib/uiStyles";
import { ACTIVE_STATUSES, profileFolderOf } from "../../pages/instancesLogic";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";

export interface ProfileFileFieldProps {
  editing: Instance | null;
  profileMode: string;
  profileName: string;
  pickerBusy: boolean;
  profileNote: string | null;
  onModeChange: (mode: string, profileName: string) => void;
  onProfileNameChange: (name: string) => void;
  onOpenProfilePicker: (currentProfileName: string) => void;
}

const CREATE_MODES = [["default", "默认"], ["custom", "自定"], ["existing", "选择"]] as const;

export default function ProfileFileField({
  editing,
  profileMode,
  profileName,
  pickerBusy,
  profileNote,
  onModeChange,
  onProfileNameChange,
  onOpenProfilePicker,
}: ProfileFileFieldProps) {
  const editingActive = editing ? ACTIVE_STATUSES.has(editing.status) : false;

  const pickerBox = (disabled: boolean) => (
    <div className="mt-2">
      <button type="button" disabled={disabled || pickerBusy} onClick={() => onOpenProfilePicker(profileName)} className={`${inputCls} flex items-center justify-between text-left`}>
        <span className={profileName ? "" : "text-(--text-faint)"}>{profileName || "点击选择实例文件"}</span>
        <ChevronDown size={14} className="shrink-0 text-(--text-faint)" />
      </button>
      {profileNote && <p className="mt-1 text-xs text-(--text-faint)">{profileNote}</p>}
    </div>
  );

  return (
    <div>
      <label className={labelCls}>实例文件</label>
      {!editing ? (
        <div>
          <div className={modeGroupCls} role="group" aria-label="实例文件方式">
            {CREATE_MODES.map(([mode, label]) => (
              <button key={mode} type="button" aria-pressed={profileMode === mode} className={modeButtonCls(profileMode === mode)} onClick={() => onModeChange(mode, "")}>
                {label}
              </button>
            ))}
          </div>
          {profileMode === "default" && <p className="mt-2 text-xs text-(--text-faint)">自动分配实例文件：P-1、P-2、P-3……已分配过的编号不会重复使用。</p>}
          {profileMode === "custom" && <input className={`${inputCls} mt-2`} value={profileName} onChange={(e) => onProfileNameChange(e.target.value)} placeholder="实例文件名称，例如：工作账号" />}
          {profileMode === "existing" && pickerBox(false)}
        </div>
      ) : (
        <div>
          <p className="text-xs text-(--text-faint)">
            当前实例文件：{profileFolderOf(editing)}<span className="font-mono">（{editing.userDataDir}）</span>
          </p>
          <div className={`${modeGroupCls} mt-2`} role="group" aria-label="实例文件方式">
            {(
              [
                ["rename", "自定", profileFolderOf(editing)],
                ["swap", "选择", ""],
              ] as const
            ).map(([mode, label, nextName]) => (
              <button key={mode} type="button" aria-pressed={profileMode === mode} disabled={editingActive} className={modeButtonCls(profileMode === mode)} onClick={() => onModeChange(mode, nextName)}>
                {label}
              </button>
            ))}
          </div>
          {profileMode === "rename" && <input className={`${inputCls} mt-2`} value={profileName} disabled={editingActive} onChange={(e) => onProfileNameChange(e.target.value)} placeholder="新的实例文件名称" />}
          {profileMode === "swap" && pickerBox(editingActive)}
          {editingActive && (
            <p className="mt-2 text-xs text-(--text-faint)">
              {editing.status === "unknown"
                ? "实例运行状态无法确认时，不能更换实例文件；实例名称与内核可以修改。"
                : "实例运行中，不能更换内核或实例文件。"}
            </p>
          )}
        </div>
      )}
    </div>
  );
}
