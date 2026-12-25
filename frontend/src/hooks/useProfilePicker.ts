// Instance-file picker for the create/edit form: the options are
// fetched fresh at open time (never the form-open cache), exactly
// one may be picked, and nothing is applied until 「选择」
// confirms. Owns only the picker state; the form dialog keeps
// rendering the picker from these values.
/** @jsxRuntime automatic */
import { useEffect, useRef, useState } from "react";
import { InstanceService } from "../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { ProfilePickerState } from "../components/instances/ProfilePickerDialog";
import { errText } from "../lib/errors";
import { createSeqGuard } from "../lib/seqGuard";

export interface ProfilePicker {
  profilePicker: ProfilePickerState | null;
  setProfilePicker: (next: ProfilePickerState | null) => void;
  pickerBusy: boolean;
  profileNote: string | null;
  setProfileNote: (next: string | null) => void;
  appliedProfileName: string | null;
  setAppliedProfileName: (next: string | null) => void;
  openProfilePicker: (currentProfileName: string) => Promise<void>;
  confirmProfilePicker: () => void;
}

export function useProfilePicker(formOpen: boolean): ProfilePicker {
  const [profilePicker, setProfilePicker] = useState<ProfilePickerState | null>(null);
  const [pickerBusy, setPickerBusy] = useState(false);
  const [profileNote, setProfileNote] = useState<string | null>(null);
  const [appliedProfileName, setAppliedProfileName] = useState<string | null>(null);
  const formOpenRef = useRef(formOpen);
  formOpenRef.current = formOpen;
  const reqGuard = useRef(createSeqGuard()).current;

  useEffect(() => {
    if (!formOpen) {
      reqGuard.invalidate();
      setProfilePicker(null);
      setPickerBusy(false);
      setAppliedProfileName(null);
      setProfileNote(null);
    }
  }, [formOpen, reqGuard]);
  useEffect(() => () => reqGuard.invalidate(), [reqGuard]);

  const openProfilePicker = async (currentProfileName: string) => {
    if (!formOpenRef.current) return;
    const seq = reqGuard.next();
    setProfileNote(null);
    setPickerBusy(true);
    try {
      const list = await InstanceService.ListAvailableProfiles();
      if (!formOpenRef.current || !reqGuard.isCurrent(seq)) return;
      const options = list ?? [];
      if (options.length === 0) {
        setProfileNote("目前没有未绑定的实例文件。");
        return;
      }
      setProfilePicker({
        options,
        picked: options.some((o) => o.name === currentProfileName) ? currentProfileName : "",
      });
    } catch (err) {
      if (!formOpenRef.current || !reqGuard.isCurrent(seq)) return;
      setProfileNote(`获取实例文件列表失败：${errText(err)}`);
    } finally {
      if (reqGuard.isCurrent(seq)) setPickerBusy(false);
    }
  };

  const confirmProfilePicker = () => {
    if (!profilePicker || !profilePicker.picked) return;
    setAppliedProfileName(profilePicker.picked);
    setProfilePicker(null);
  };

  return {
    profilePicker,
    setProfilePicker,
    pickerBusy,
    profileNote,
    setProfileNote,
    appliedProfileName,
    setAppliedProfileName,
    openProfilePicker,
    confirmProfilePicker,
  };
}
