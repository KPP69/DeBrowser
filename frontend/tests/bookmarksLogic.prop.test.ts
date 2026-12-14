import test from "node:test";
import assert from "node:assert/strict";
import {
  buildTree,
  folderOptions,
  searchVisibleIds,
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

test("searchVisibleIds terminates on arbitrary cyclic parent graphs", () => {
  const rand = mulberry32(0xde007);
  for (let trial = 0; trial < 50; trial++) {
    const nodes = generateArbitraryGraph(rand, trial);
    const visible = searchVisibleIds(nodes, `needle-${trial}`);
    assert.ok(visible !== null);
    assert.ok(visible.has(`n-${nodes.length - 1}`));
    assert.ok(visible.size <= nodes.length);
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
    const expectedFolders = nodes.filter((n) => n.kind === "folder").length;
    assert.ok(folders.length <= expectedFolders, `trial ${trial}: duplicate folder in folderOptions`);
    const folderIds = new Set(folders.map((f) => f.id));
    assert.equal(folderIds.size, folders.length, `trial ${trial}: duplicate folder IDs`);
  }
});
