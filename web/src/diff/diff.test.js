// Run with: node --test web/src/diff/
import assert from "node:assert/strict";
import { test } from "node:test";
import { highlightLine, langFor } from "./highlight.js";
import { decorate, fullRows, hunkRows, splitRows } from "./rows.js";
import { changedRanges, markRanges } from "./words.js";

const text = (tokens) => tokens.map((t) => t.text).join("");
const kinds = (tokens) => tokens.filter((t) => t.kind).map((t) => [t.kind, t.text]);

test("highlighting keeps the text and finds tokens", () => {
  const line = `func f() { return "a // b", 12 } // done`;
  const { tokens } = highlightLine(line, "go");
  assert.equal(text(tokens), line);
  assert.deepEqual(kinds(tokens), [["kw", "func"], ["kw", "return"], ["str", '"a // b"'], ["num", "12"], ["com", "// done"]]);
});

test("open comments carry to the next line", () => {
  const first = highlightLine("x /* start", "js");
  const second = highlightLine("still */ const y", "js", first.open);
  assert.deepEqual(kinds(second.tokens), [["com", "still */"], ["kw", "const"]]);
  assert.equal(second.open, null);
});

test("odd input stays intact", () => {
  for (const line of ['"unterminated \\', "<script>alert(1)</script>", "é ✓ 'x", "x".repeat(5000)]) {
    assert.equal(text(highlightLine(line, "js").tokens), line);
  }
  assert.equal(langFor("a/b.JSX"), "js");
  assert.equal(langFor("Makefile"), null);
  assert.equal(highlightLine("a#b # c", "sh").tokens.at(-1).text, "# c");
});

test("changed words", () => {
  const [a, b] = changedRanges("const size = 10;", "const size = 20;");
  assert.deepEqual([a, b], [[[13, 15]], [[13, 15]]]);
  assert.equal(changedRanges("alpha beta", "gamma delta"), null);
  const marked = markRanges([{ text: "const size = 10;", kind: "" }], a);
  assert.equal(text(marked), "const size = 10;");
  assert.deepEqual(marked.filter((t) => t.changed).map((t) => t.text), ["10"]);
});

const ctx = (n) => ({ t: " ", old: n, new: n, text: "c" + n });

test("gaps between hunks", () => {
  const hunks = [
    { new_start: 5, new_lines: 7, lines: [ctx(5), ctx(6), ctx(7), { t: "+", new: 8, text: "a" }, ctx(9), ctx(10), ctx(11)] },
    { new_start: 40, new_lines: 2, lines: [ctx(40), { t: "+", new: 41, text: "b" }] },
  ];
  const gaps = hunkRows(hunks).filter((r) => r.gap).map((r) => r.gap);
  assert.deepEqual(gaps, [{ from: 1, to: 4, count: 4 }, { from: 12, to: 39, count: 28 }]);
});

test("revealing lines of a whole file", () => {
  const lines = Array.from({ length: 20 }, (_, i) => ctx(i + 1));
  lines[9] = { t: "+", new: 10, text: "new" };
  const shown = (rows) => rows.filter((r) => r.line).map((r) => r.line.new);
  assert.deepEqual(shown(fullRows(lines, [])), [7, 8, 9, 10, 11, 12, 13]);
  const rows = fullRows(lines, [[1, 2]]);
  assert.deepEqual(shown(rows), [1, 2, 7, 8, 9, 10, 11, 12, 13]);
  assert.deepEqual(rows[2].gap, { from: 3, to: 6, count: 4 });
});

test("lines with comments are shown", () => {
  const lines = Array.from({ length: 20 }, (_, i) => ctx(i + 1));
  const rows = fullRows(lines, [], new Set(["old:10"]));
  assert.deepEqual(rows.filter((r) => r.line).map((r) => r.line.new), [7, 8, 9, 10, 11, 12, 13]);
});

test("split view pairs replacements", () => {
  const lines = decorate([ctx(1), { t: "-", old: 2, text: "a = 1" }, { t: "+", new: 2, text: "a = 2" }, { t: "+", new: 3, text: "z" }], "js");
  const rows = splitRows(lines.map((line) => ({ line })));
  assert.equal(rows.length, 3);
  assert.equal(rows[1].left.old, 2);
  assert.equal(rows[1].right.new, 2);
  assert.equal(rows[2].left, null);
  assert.ok(rows[1].right.tokens.some((t) => t.changed));
});
