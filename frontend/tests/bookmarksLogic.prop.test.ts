import test from "node:test";
import assert from "node:assert/strict";
import {
  buildTree,
  descendantIds,
  folderOptions,
  searchVisibleIds,
  selectionScope,
  siblingIds,
  visibleRows,
  type LibraryNodeLike,
} from "../src/pages/bookmarksLogic.ts";

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

function generateArbitraryGraph(rand: () => number, trial: number): LibraryNodeLike[] {
  const count = 3 + Math.floor(rand() * 15);
  const nodes: LibraryNodeLike[] = [];
  for (let i = 0; i < count; i++) {
    const parentIdx = rand() < 0.15 ? -1 : Math.floor(rand() * count);
    nodes.push({
      id: `n-${i}`,
      kind: i % 2 === 0 ? "folder" : "bookmark",
      name: i === count - 1 ? `needle-${trial}` : `item-${i}`,
      url: i % 2 === 1 ? `https://example.com/${i}` : "",
      parentId: parentIdx < 0 ? null : `n-${parentIdx}`,
      sortOrder: Math.floor(rand() * 5),
      createdAt: `2026-01-01T00:00:${String(i).padStart(2, "0")}Z`,
    });
  }
  return nodes;
}

test("searchVisibleIds terminates and returns exact match + ancestor closure on arbitrary cyclic graphs", () => {
  const rand = mulberry32(0xde007);
  for (let trial = 0; trial < 50; trial++) {
    const nodes = generateArbitraryGraph(rand, trial);
    assert.equal(searchVisibleIds(nodes, ""), null, `trial ${trial}: empty query must return null`);
    assert.equal(searchVisibleIds(nodes, "   "), null, `trial ${trial}: whitespace query must return null`);

    const query = `needle-${trial}`;
    const visible = searchVisibleIds(nodes, query);
    assert.ok(visible !== null);

    // Build exact expected set: matching nodes + all reachable ancestors.
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const expected = new Set<string>();
    for (const n of nodes) {
      const hit =
        n.name.toLowerCase().includes(query) ||
        (n.kind === "bookmark" && n.url.toLowerCase().includes(query));
      if (!hit) continue;
      let cur: string | null | undefined = n.id;
      const seen = new Set<string>();
      while (cur && !seen.has(cur)) {
        seen.add(cur);
        expected.add(cur);
        cur = byId.get(cur)?.parentId ?? null;
      }
    }

    assert.equal(visible.size, expected.size, `trial ${trial}: unexpected extra or missing visible ids`);
    for (const id of expected) {
      assert.ok(visible.has(id), `trial ${trial}: missing expected id ${id}`);
    }
    assert.ok(visible.has(`n-${nodes.length - 1}`));
  }
});

test("buildTree and folderOptions terminate and conserve every node on arbitrary cyclic graphs", () => {
  const rand = mulberry32(0xde007b);
  for (let trial = 0; trial < 100; trial++) {
    const nodes = generateArbitraryGraph(rand, trial);
    const tree = buildTree(nodes);
    const rows = visibleRows(tree, new Set());
    assert.equal(rows.length, nodes.length, `trial ${trial}: node conservation violated`);
    const seen = new Set(rows.map((r) => r.node.id));
    assert.equal(seen.size, nodes.length, `trial ${trial}: duplicate or missing node in tree`);

    const folders = folderOptions(nodes);
    const byId = new Map(nodes.map((n) => [n.id, n]));
    const expectedFolders = nodes.filter((n) => n.kind === "folder").length;
    assert.ok(folders.length <= expectedFolders, `trial ${trial}: more folders than exist`);
    const folderIds = new Set(folders.map((f) => f.id));
    assert.equal(folderIds.size, folders.length, `trial ${trial}: duplicate folder IDs`);
    for (const f of folders) {
      assert.equal(byId.get(f.id)?.kind, "folder", `trial ${trial}: non-folder in folderOptions`);
      assert.ok(f.depth >= 0, `trial ${trial}: negative folder depth`);
    }
  }
});

test("descendantIds, selectionScope, and siblingIds terminate and preserve invariants on cyclic graphs", () => {
  const rand = mulberry32(0xde007c);
  for (let trial = 0; trial < 100; trial++) {
    const nodes = generateArbitraryGraph(rand, trial);
    const totalBookmarks = nodes.filter((n) => n.kind !== "folder").length;
    const totalFolders = nodes.filter((n) => n.kind === "folder").length;

    // descendantIds always contains the seed node and terminates on cycles
    for (const n of nodes) {
      const desc = descendantIds(nodes, n.id);
      assert.ok(desc.has(n.id), `trial ${trial}: descendantIds missing self ${n.id}`);
      assert.ok(desc.size <= nodes.length, `trial ${trial}: descendantIds exceeded graph size`);
    }

    // selectionScope never double-counts and is bounded by total library counts
    const selected = new Set<string>();
    for (const n of nodes) {
      if (rand() < 0.4) selected.add(n.id);
    }
    const scope = selectionScope(nodes, selected);
    assert.equal(scope.total, scope.bookmarks + scope.folders);
    assert.ok(scope.bookmarks <= totalBookmarks);
    assert.ok(scope.folders <= totalFolders);
    assert.ok(scope.total >= selected.size, `trial ${trial}: scope must cover at least selected nodes`);

    // siblingIds partitions all nodes by parentId without loss or duplication
    const parentKeys = new Set<string | null>([null]);
    for (const n of nodes) parentKeys.add(n.parentId ?? null);
    let partitioned = 0;
    const seenSibs = new Set<string>();
    for (const p of parentKeys) {
      const sibs = siblingIds(nodes, p);
      partitioned += sibs.length;
      for (const id of sibs) {
        assert.equal(seenSibs.has(id), false, `trial ${trial}: duplicate sibling ${id}`);
        seenSibs.add(id);
      }
    }
    assert.equal(partitioned, nodes.length, `trial ${trial}: siblingIds did not partition all nodes`);
  }
});
