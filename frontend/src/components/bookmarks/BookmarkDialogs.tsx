// 书签新建/编辑弹窗：输入状态与校验归组件内部所有（名称、网址、
// 所属文件夹、当前页签、错误），父组件只传文件夹选项、busy 与
// 提交回调。Esc 关闭、输入框内 Enter 提交由 Modal 提供。
// 校验：名称必填；书签的网址必填；文件夹不需要网址。提交时去首尾
// 空格；页面回调失败时错误显示在弹窗内，弹窗保持打开。
/** @jsxRuntime automatic */
import { useState, type ReactNode } from "react";
import { Modal } from "../Modal";
import { errText } from "../../lib/errors";

export type BookmarkDialogTab = "bookmark" | "folder";

export interface FolderOption {
  id: string;
  name: string;
  depth: number;
}

export interface CreateBookmarkInput {
  kind: string;
  name: string;
  url: string;
  parentId: string | null;
}

export interface UpdateBookmarkInput {
  id: string;
  name: string;
  url: string;
  parentId: string | null;
}

export interface BookmarkNodeLike {
  id: string;
  kind: string;
  name: string;
  url: string;
  parentId?: string | null;
}

function BookmarkFormModal(props: {
  header: ReactNode;
  isBookmark: boolean;
  name: string;
  url: string;
  parentId: string;
  folders: FolderOption[];
  folderLabel: string;
  namePlaceholder?: string;
  urlPlaceholder?: string;
  note?: string;
  error: string | null;
  busy: boolean;
  onNameChange: (v: string) => void;
  onUrlChange: (v: string) => void;
  onParentChange: (v: string) => void;
  onClose: () => void;
  onSubmit: () => void;
}) {
  return (
    <Modal
      open
      title=""
      hideTitle
      onClose={props.onClose}
      onSubmit={props.onSubmit}
      footer={
        <>
          <button type="button" className="rounded-md bg-(--hover-bg) px-3 py-1.5 text-sm" onClick={props.onClose}>
            取消
          </button>
          <button
            type="button"
            className="rounded-md bg-(--accent) px-3 py-1.5 text-sm text-(--accent-contrast) disabled:opacity-50"
            disabled={props.busy}
            onClick={props.onSubmit}
          >
            保存
          </button>
        </>
      }
    >
      {props.header}
      <div className="mt-3 flex flex-col gap-3">
        <label className="flex flex-col gap-1 text-sm">
          名称
          <input
            className="rounded-md border border-(--border) bg-(--input-bg) px-2 py-1.5"
            value={props.name}
            onChange={(e) => props.onNameChange(e.target.value)}
            placeholder={props.namePlaceholder}
          />
        </label>
        {props.isBookmark && (
          <label className="flex flex-col gap-1 text-sm">
            网址
            <input
              className="rounded-md border border-(--border) bg-(--input-bg) px-2 py-1.5"
              value={props.url}
              onChange={(e) => props.onUrlChange(e.target.value)}
              placeholder={props.urlPlaceholder}
            />
          </label>
        )}
        <label className="flex flex-col gap-1 text-sm">
          {props.folderLabel}
          <select
            className="w-full rounded-md border border-(--border) bg-(--input-bg) px-2 py-1.5 text-sm"
            value={props.parentId}
            onChange={(e) => props.onParentChange(e.target.value)}
          >
            <option value="">根目录</option>
            {props.folders.map((f) => (
              <option key={f.id} value={f.id}>
                {"　".repeat(f.depth)}
                {f.name}
              </option>
            ))}
          </select>
        </label>
        {props.note && <p className="text-xs text-(--text-faint)">{props.note}</p>}
        {props.error && <p className="text-sm text-(--danger)">{props.error}</p>}
      </div>
    </Modal>
  );
}

function validateBookmarkFields(name: string, url: string, isBookmark: boolean): string | null {
  if (!name.trim()) return "请填写名称。";
  if (isBookmark && !url.trim()) return "请填写网址。";
  return null;
}

export function CreateBookmarkDialog(props: {
  folders: FolderOption[];
  busy: boolean;
  onClose: () => void;
  onSubmit: (input: CreateBookmarkInput) => Promise<void>;
}) {
  const [tab, setTab] = useState<BookmarkDialogTab>("bookmark");
  const [name, setName] = useState("");
  const [url, setUrl] = useState("");
  const [parentId, setParentId] = useState("");
  const [error, setError] = useState<string | null>(null);
  const isBookmark = tab === "bookmark";

  const submit = async () => {
    if (props.busy) return;
    const validationErr = validateBookmarkFields(name, url, isBookmark);
    if (validationErr) {
      setError(validationErr);
      return;
    }
    setError(null);
    try {
      await props.onSubmit({
        kind: tab,
        name: name.trim(),
        url: isBookmark ? url.trim() : "",
        parentId: parentId === "" ? null : parentId,
      });
    } catch (e) {
      setError(errText(e));
    }
  };

  return (
    <BookmarkFormModal
      header={
        <div className="flex items-center gap-2">
          <h3 className="text-base font-semibold">新建</h3>
          <div className="ml-auto flex rounded-md bg-(--hover-bg) p-0.5">
            {(["bookmark", "folder"] as BookmarkDialogTab[]).map((t) => (
              <button
                key={t}
                type="button"
                className={
                  "rounded px-3 py-1 text-sm " +
                  (tab === t ? "bg-(--accent) text-(--accent-contrast)" : "text-(--text-main)")
                }
                onClick={() => {
                  setTab(t);
                  setError(null);
                }}
              >
                {t === "bookmark" ? "书签" : "文件夹"}
              </button>
            ))}
          </div>
        </div>
      }
      isBookmark={isBookmark}
      name={name}
      url={url}
      parentId={parentId}
      folders={props.folders}
      folderLabel={isBookmark ? "文件夹（可选）" : "上级文件夹"}
      namePlaceholder={isBookmark ? "书签名称" : "文件夹名称"}
      urlPlaceholder="https://example.com/"
      error={error}
      busy={props.busy}
      onNameChange={setName}
      onUrlChange={setUrl}
      onParentChange={setParentId}
      onClose={props.onClose}
      onSubmit={() => void submit()}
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
  const [name, setName] = useState(props.node.name);
  const [url, setUrl] = useState(props.node.url);
  const [parentId, setParentId] = useState(props.node.parentId ?? "");
  const [error, setError] = useState<string | null>(null);
  const isBookmark = props.node.kind === "bookmark";

  const submit = async () => {
    if (props.busy) return;
    const validationErr = validateBookmarkFields(name, url, isBookmark);
    if (validationErr) {
      setError(validationErr);
      return;
    }
    setError(null);
    try {
      await props.onSubmit({
        id: props.node.id,
        name: name.trim(),
        url: isBookmark ? url.trim() : "",
        parentId: parentId === "" ? null : parentId,
      });
    } catch (e) {
      setError(errText(e));
    }
  };

  return (
    <BookmarkFormModal
      header={<h3 className="text-base font-semibold">编辑{isBookmark ? "书签" : "文件夹"}</h3>}
      isBookmark={isBookmark}
      name={name}
      url={url}
      parentId={parentId}
      folders={props.folders}
      folderLabel="所属文件夹"
      note="编辑只修改资源库，不会修改已同步到实例中的书签。"
      error={error}
      busy={props.busy}
      onNameChange={setName}
      onUrlChange={setUrl}
      onParentChange={setParentId}
      onClose={props.onClose}
      onSubmit={() => void submit()}
    />
  );
}
