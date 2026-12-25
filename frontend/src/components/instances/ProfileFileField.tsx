/** @jsxRuntime automatic */
import { ChevronDown } from "lucide-react";
import { SegmentedControl, type SegmentedOption } from "../ui";
import { inputCls, labelCls } from "../../lib/uiStyles";
import { ACTIVE_STATUSES, profileFolderOf } from "../../pages/instancesLogic";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";

export interface ProfileFileFieldProps {
  editing: Instance | null;
  profileMode: string;
  profileName: string;
  pickerBusy: boolean;
  disabled?: boolean;
  profileNote: string | null;
  onModeChange: (mode: string, profileName: string) => void;
  onProfileNameChange: (name: string) => void;
  onOpenProfilePicker: (currentProfileName: string) => void;
}

const CREATE_MODE_OPTIONS: readonly SegmentedOption<string>[] = [
  { value: "default", label: "默认" },
  { value: "custom", label: "自定" },
  { value: "existing", label: "选择" },
];

const EDIT_MODE_OPTIONS: readonly SegmentedOption<string>[] = [
  { value: "rename", label: "自定" },
  { value: "swap", label: "选择" },
];

export default function ProfileFileField({
  editing,
  profileMode,
  profileName,
  pickerBusy,
  disabled = false,
  profileNote,
  onModeChange,
  onProfileNameChange,
  onOpenProfilePicker,
}: ProfileFileFieldProps) {
  const editingActive = editing ? ACTIVE_STATUSES.has(editing.status) : false;

  const pickerBox = (fieldDisabled: boolean) => (
    <div className="mt-2">
      <button type="button" disabled={disabled || fieldDisabled || pickerBusy} onClick={() => onOpenProfilePicker(profileName)} className={`${inputCls} flex items-center justify-between text-left`}>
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
          <SegmentedControl
            ariaLabel="实例文件方式"
            disabled={disabled}
            options={CREATE_MODE_OPTIONS}
            value={profileMode}
            onChange={(mode) => onModeChange(mode, "")}
          />
          {profileMode === "default" && <p className="mt-2 text-xs text-(--text-faint)">自动分配实例文件：P-1、P-2、P-3……已分配过的编号不会重复使用。</p>}
          {profileMode === "custom" && <input className={`${inputCls} mt-2`} value={profileName} disabled={disabled} onChange={(e) => onProfileNameChange(e.target.value)} placeholder="实例文件名称，例如：工作账号" />}
          {profileMode === "existing" && pickerBox(false)}
        </div>
      ) : (
        <div>
          <p className="text-xs text-(--text-faint)">
            当前实例文件：{profileFolderOf(editing)}<span className="font-mono">（{editing.userDataDir}）</span>
          </p>
          <SegmentedControl
            className="mt-2"
            ariaLabel="实例文件方式"
            disabled={disabled || editingActive}
            options={EDIT_MODE_OPTIONS}
            value={profileMode}
            onChange={(mode) => onModeChange(mode, mode === "rename" ? profileFolderOf(editing) : "")}
          />
          {profileMode === "rename" && <input className={`${inputCls} mt-2`} value={profileName} disabled={disabled || editingActive} onChange={(e) => onProfileNameChange(e.target.value)} placeholder="新的实例文件名称" />}
          {profileMode === "swap" && pickerBox(editingActive)}
          {editingActive && (
            <p className="mt-2 text-xs text-(--text-faint)">
              {editing.status === "unknown"
                ? "实例运行状态无法确认时，不能更换内核或实例文件；仅可修改实例名称。"
                : "实例运行中，不能更换内核或实例文件。"}
            </p>
          )}
        </div>
      )}
    </div>
  );
}
