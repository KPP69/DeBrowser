import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { InstanceService } from "../../../bindings/github.com/KPP69/DeBrowser/internal/service";
import type { Instance } from "../../../bindings/github.com/KPP69/DeBrowser/internal/model";
import { Modal, ModalFooter } from "../Modal";
import { ErrorState, LoadingState, SegmentedControl, type SegmentedOption } from "../ui";
import { errText } from "../../lib/errors";
import { createSeqGuard } from "../../lib/seqGuard";
import { inputCls } from "../../lib/uiStyles";

export type BookmarkDialogTab = "bookmark" | "folder";
export interface FolderOption { id: string; name: string; depth: number }
export interface CreateBookmarkInput { kind: string; name: string; url: string; parentId: string | null }
export interface UpdateBookmarkInput { id: string; name: string; url: string; parentId: string | null }
export interface BookmarkNodeLike { id: string; kind: string; name: string; url: string; parentId?: string | null }

const CREATE_TAB_OPTIONS: readonly SegmentedOption<BookmarkDialogTab>[] = [
  { value: "bookmark", label: "书签" },
  { value: "folder", label: "文件夹" },
];

function BookmarkFormModal(props: {
  header: ReactNode;
  isBookmark: boolean;
  initialName?: string;
  initialUrl?: string;
  initialParentId?: string;
  folders: FolderOption[];
  folderLabel: string;
  namePlaceholder?: string;
  urlPlaceholder?: string;
  note?: string;
  busy: boolean;
  onClose: () => void;
  onValidSubmit: (fields: { name: string; url: string; parentId: string | null }) => Promise<void>;
}) {
  const [name, setName] = useState(props.initialName ?? "");
  const [url, setUrl] = useState(props.initialUrl ?? "");
  const [parentId, setParentId] = useState(props.initialParentId ?? "");
  const [error, setError] = useState<string | null>(null);

  useEffect(() => { setError(null); }, [props.isBookmark]);

  const submit = async () => {
    if (props.busy) return;
    if (!name.trim()) { setError("请填写名称。"); return; }
    if (props.isBookmark && !url.trim()) { setError("请填写网址。"); return; }
    setError(null);
    try {
      await props.onValidSubmit({ name: name.trim(), url: props.isBookmark ? url.trim() : "", parentId: parentId || null });
    } catch (e) {
      setError(errText(e));
    }
  };

  const handleClose = () => {
    if (!props.busy) props.onClose();
  };

  return (
    <Modal
      open
      title={props.isBookmark ? "书签表单" : "文件夹表单"}
      hideTitle
      busy={props.busy}
      onClose={handleClose}
      onSubmit={() => void submit()}
      footer={<ModalFooter busy={props.busy} cancelDisabled={props.busy} submitDisabled={props.busy} submitLabel="保存" onCancel={handleClose} onSubmit={() => void submit()} />}
    >
      {props.header}
      <div className="mt-3 flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-sm">
          名称
          <input data-autofocus className={inputCls} value={name} disabled={props.busy} onChange={(e) => setName(e.target.value)} placeholder={props.namePlaceholder} />
        </label>
        {props.isBookmark && (
          <label className="flex flex-col gap-1 text-sm">
            网址
            <input className={inputCls} value={url} disabled={props.busy} onChange={(e) => setUrl(e.target.value)} placeholder={props.urlPlaceholder} />
          </label>
        )}
        <label className="flex flex-col gap-1 text-sm">
          {props.folderLabel}
          <select className={inputCls} value={parentId} disabled={props.busy} onChange={(e) => setParentId(e.target.value)}>
            <option value="">根目录</option>
            {props.folders.map((f) => <option key={f.id} value={f.id}>{"　".repeat(f.depth)}{f.name}</option>)}
          </select>
        </label>
        {props.note && <p className="text-xs text-(--text-faint)">{props.note}</p>}
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}

export function CreateBookmarkDialog(props: {
  folders: FolderOption[];
  busy: boolean;
  onClose: () => void;
  onSubmit: (input: CreateBookmarkInput) => Promise<void>;
}) {
  const [tab, setTab] = useState<BookmarkDialogTab>("bookmark");
  const isBookmark = tab === "bookmark";

  return (
    <BookmarkFormModal
      header={
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold">新建</h3>
          <SegmentedControl
            className="ml-auto"
            options={CREATE_TAB_OPTIONS}
            value={tab}
            disabled={props.busy}
            onChange={setTab}
          />
        </div>
      }
      isBookmark={isBookmark}
      folders={props.folders}
      folderLabel={isBookmark ? "文件夹（可选）" : "上级文件夹"}
      namePlaceholder={isBookmark ? "书签名称" : "文件夹名称"}
      urlPlaceholder="https://example.com/"
      busy={props.busy}
      onClose={props.onClose}
      onValidSubmit={(fields) => props.onSubmit({ kind: tab, ...fields })}
    />
  );
}

export function EditBookmarkDialog(props: {
  node: BookmarkNodeLike;
  folders: FolderOption[];
  busy: boolean;
  onClose: () => void;
  onSubmit: (input: UpdateBookmarkInput) => Promise<void>;
}) {
  const isBookmark = props.node.kind === "bookmark";
  return (
    <BookmarkFormModal
      header={<h3 className="text-base font-semibold">编辑{isBookmark ? "书签" : "文件夹"}</h3>}
      isBookmark={isBookmark}
      initialName={props.node.name}
      initialUrl={props.node.url}
      initialParentId={props.node.parentId ?? ""}
      folders={props.folders}
      folderLabel="所属文件夹"
      note="编辑只修改资源库，不会修改已同步到实例中的书签。"
      busy={props.busy}
      onClose={props.onClose}
      onValidSubmit={(fields) => props.onSubmit({ id: props.node.id, ...fields })}
    />
  );
}

export function ImportFromInstanceDialog(props: {
  busy: boolean;
  onClose: () => void;
  onSubmit: (instanceId: string) => Promise<void>;
}) {
  const [instances, setInstances] = useState<Instance[]>([]);
  const [loading, setLoading] = useState(true);
  const [selectedId, setSelectedId] = useState("");
  const [loadError, setLoadError] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const loadGuard = useRef(createSeqGuard()).current;

  const loadInstances = useCallback(async () => {
    const seq = loadGuard.next();
    setLoading(true);
    setLoadError(null);
    try {
      const list = await InstanceService.ListInstances();
      if (!loadGuard.isCurrent(seq)) return;
      const arr = list ?? [];
      setInstances(arr);
      const firstImportable = arr.find((i) => i.status === "stopped" || i.status === "error");
      setSelectedId(firstImportable ? firstImportable.id : "");
    } catch (e: unknown) {
      if (!loadGuard.isCurrent(seq)) return;
      setLoadError(`加载实例列表失败：${errText(e)}`);
    } finally {
      if (loadGuard.isCurrent(seq)) setLoading(false);
    }
  }, [loadGuard]);

  useEffect(() => {
    void loadInstances();
    return () => loadGuard.invalidate();
  }, [loadInstances, loadGuard]);

  const handleClose = () => {
    if (!props.busy) props.onClose();
  };

  const submit = async () => {
    if (props.busy) return;
    if (!selectedId) {
      setError("请选择一个已关闭的实例。");
      return;
    }
    setError(null);
    try {
      await props.onSubmit(selectedId);
    } catch (e) {
      setError(errText(e));
    }
  };

  const stoppedInstances = instances.filter((i) => i.status === "stopped" || i.status === "error");
  const selectRef = useRef<HTMLSelectElement | null>(null);

  useEffect(() => {
    if (!loading && stoppedInstances.length > 0) {
      selectRef.current?.focus();
    }
  }, [loading, stoppedInstances.length]);

  return (
    <Modal
      open
      title="从实例导入书签"
      busy={props.busy}
      onClose={handleClose}
      onSubmit={() => void submit()}
      footer={
        <ModalFooter
          busy={props.busy}
          cancelDisabled={props.busy}
          submitDisabled={props.busy || loading || !selectedId}
          submitLabel="开始导入"
          onCancel={handleClose}
          onSubmit={() => void submit()}
        />
      }
    >
      <div className="flex flex-col gap-3">
        <p className="text-xs leading-relaxed text-(--text-dim)">
          从已关闭浏览器实例的书签栏、其他书签与已同步书签中提取有效书签到资源库，同级重复项将自动跳过，不会修改原实例文件。
        </p>
        {loading ? (
          <LoadingState label="正在加载实例列表…" />
        ) : loadError && instances.length === 0 ? (
          <ErrorState message={loadError} onRetry={() => void loadInstances()} />
        ) : instances.length === 0 ? (
          <p className="text-sm text-(--text-faint)">尚无浏览器实例，请先在「浏览器实例」页面创建实例。</p>
        ) : (
          <label className="flex flex-col gap-1 text-sm">
            来源实例
            <select
              ref={selectRef}
              data-autofocus
              className={inputCls}
              value={selectedId}
              disabled={props.busy || stoppedInstances.length === 0}
              onChange={(e) => {
                setSelectedId(e.target.value);
                setError(null);
              }}
            >
              {stoppedInstances.length === 0 ? (
                <option value="">暂无已关闭的实例（请先关闭目标浏览器）</option>
              ) : (
                instances.map((inst) => {
                  const isImportable = inst.status === "stopped" || inst.status === "error";
                  const suffix = isImportable
                    ? ""
                    : inst.status === "unknown"
                      ? "（状态无法确认）"
                      : "（运行中，请先关闭）";
                  return (
                    <option key={inst.id} value={inst.id} disabled={!isImportable}>
                      {inst.name}{suffix}
                    </option>
                  );
                })
              )}
            </select>
          </label>
        )}
        {error && <p className="text-sm text-(--danger)">{error}</p>}
      </div>
    </Modal>
  );
}
