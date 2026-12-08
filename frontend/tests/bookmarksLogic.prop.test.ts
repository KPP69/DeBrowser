import test from "node:test";
import assert from "node:assert/strict";
import { searchVisibleIds, type LibraryNodeLike } from "../src/pages/bookmarksLogic.ts";

function mulberry32(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

test("searchVisibleIds terminates on arbitrary cyclic parent graphs", () => {
  const rand = mulberry32(0xde007);
  for (let trial = 0; trial < 50; trial++) {
    const count = 3 + Math.floor(rand() * 12);
    const nodes: LibraryNodeLike[] = [];
    for (let i = 0; i < count; i++) {
      const parentIdx = rand() < 0.15 ? -1 : Math.floor(rand() * count);
      nodes.push({
        id: `n-${i}`,
        kind: i % 2 === 0 ? "folder" : "bookmark",
        name: i === count - 1 ? `needle-${trial}` : `item-${i}`,
        url: i % 2 === 1 ? `https://example.com/${i}` : "",
        parentId: parentIdx < 0 ? null : `n-${parentIdx}`,
        sortOrder: i,
        createdAt: "2026-01-01T00:00:00Z",
      });
    }
    const visible = searchVisibleIds(nodes, `needle-${trial}`);
    assert.ok(visible !== null);
    assert.ok(visible.has(`n-${count - 1}`));
    assert.ok(visible.size <= count);
  }
});
