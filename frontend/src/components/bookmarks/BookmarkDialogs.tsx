/** @jsxRuntime automatic */
import { useEffect, useState, type ReactNode } from "react";
import { Modal, ModalFooter } from "../Modal";
import { SegmentedControl, type SegmentedOption } from "../ui";
import { errText } from "../../lib/errors";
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
          <input className={inputCls} value={name} disabled={props.busy} onChange={(e) => setName(e.target.value)} placeholder={props.namePlaceholder} />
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
