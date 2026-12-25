import { test } from "node:test";
import assert from "node:assert/strict";
import { createExclusiveGuard, createLayerStack } from "../src/lib/seqGuard.ts";

test("createExclusiveGuard: rejected concurrent tryBegin never invalidates active seq", () => {
  const g = createExclusiveGuard();
  const seq1 = g.tryBegin();
  assert.notEqual(seq1, null);
  assert.equal(g.isBusy(), true);
  assert.equal(g.isCurrent(seq1!), true);

  // Rapid double-invoke in the same tick must be dropped without bumping seq.
  assert.equal(g.tryBegin(), null);
  assert.equal(g.tryBegin(), null);
  assert.equal(g.isCurrent(seq1!), true);

  g.end(seq1!);
  assert.equal(g.isBusy(), false);
  const seq2 = g.tryBegin();
  assert.notEqual(seq2, null);
  assert.notEqual(seq2, seq1);
  assert.equal(g.isCurrent(seq1!), false);
  assert.equal(g.isCurrent(seq2!), true);
  g.end(seq2!);
});

test("createExclusiveGuard: invalidate cancels active seq and stale end cannot unlock newer call", () => {
  const g = createExclusiveGuard();
  const seq1 = g.tryBegin()!;
  g.invalidate();
  assert.equal(g.isCurrent(seq1), false);
  assert.equal(g.isBusy(), false);

  const seq2 = g.tryBegin()!;
  // Stale Call 1 finishing late must not release Call 2's busy lock.
  g.end(seq1);
  assert.equal(g.isBusy(), true);
  assert.equal(g.isCurrent(seq2), true);
  g.end(seq2);
  assert.equal(g.isBusy(), false);
});

test("createLayerStack: typed dialog vs popover distinguishes isTop from isTopOfKind", () => {
  const stack = createLayerStack();
  const modalA = {};
  const popover = {};
  const modalB = {};

  stack.push(modalA, "dialog");
  assert.equal(stack.isTop(modalA), true);
  assert.equal(stack.isTopOfKind(modalA, "dialog"), true);

  // Pushing a popover leaves modalA as top dialog while popover is overall top.
  stack.push(popover, "popover");
  assert.equal(stack.isTop(popover), true);
  assert.equal(stack.isTop(modalA), false);
  assert.equal(stack.isTopOfKind(modalA, "dialog"), true);
  assert.equal(stack.isTopOfKind(popover, "popover"), true);

  // Pushing a second dialog makes modalB both overall top and top dialog.
  stack.push(modalB, "dialog");
  assert.equal(stack.isTop(modalB), true);
  assert.equal(stack.isTopOfKind(modalB, "dialog"), true);
  assert.equal(stack.isTopOfKind(modalA, "dialog"), false);

  stack.remove(modalB);
  stack.remove(popover);
  assert.equal(stack.isTop(modalA), true);
  assert.equal(stack.isTopOfKind(modalA, "dialog"), true);
  stack.remove(modalA);
  assert.equal(stack.size(), 0);
});
