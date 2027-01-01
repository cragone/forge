// Turns the hunks of one file into the rows the page shows.

import { highlightLine } from "./highlight.js";
import { changedRanges, markRanges } from "./words.js";

export const contextLines = 3;

// decorate gives each line its tokens: syntax colors, plus the changed words of
// a removed line and the added line that replaced it.
export function decorate(lines, lang) {
  let openOld = null;
  let openNew = null;
  const out = lines.map((line) => {
    let tokens;
    if (line.t === "-") {
      ({ tokens, open: openOld } = highlightLine(line.text, lang, openOld));
    } else {
      const result = highlightLine(line.text, lang, openNew);
      ({ tokens, open: openNew } = result);
      if (line.t === " ") openOld = openNew;
    }
    return { ...line, tokens };
  });
  for (const { removed, added } of changeBlocks(out)) {
    for (let i = 0; i < Math.min(removed.length, added.length); i++) {
      const marks = changedRanges(removed[i].text, added[i].text);
      if (!marks) continue;
      removed[i].tokens = markRanges(removed[i].tokens, marks[0]);
      added[i].tokens = markRanges(added[i].tokens, marks[1]);
    }
  }
  return out;
}

function changeBlocks(lines) {
  const blocks = [];
  let block = null;
  for (const line of lines) {
    if (line.t === " ") {
      block = null;
      continue;
    }
    if (!block || (line.t === "-" && block.added.length)) {
      block = { removed: [], added: [] };
      blocks.push(block);
    }
    (line.t === "-" ? block.removed : block.added).push(line);
  }
  return blocks;
}

// hunkRows lists the lines of a default diff with a gap row wherever unchanged
// lines are left out. A gap's count is null when it is not known.
export function hunkRows(hunks) {
  const rows = [];
  let next = 1; // the first new-side line not yet shown
  hunks.forEach((hunk) => {
    const first = hunk.new_lines ? hunk.new_start : hunk.new_start + 1;
    if (first > next) rows.push({ gap: { from: next, to: first - 1, count: first - next } });
    for (const line of hunk.lines) rows.push({ line });
    next = first + hunk.new_lines;
  });
  const last = hunks[hunks.length - 1];
  if (last) {
    let trailing = 0;
    while (trailing < last.lines.length && last.lines[last.lines.length - 1 - trailing].t === " ") trailing++;
    // Less context than asked for means the file ends here.
    if (trailing >= contextLines) rows.push({ gap: { from: next, to: null, count: null } });
  }
  return rows;
}

// lineKeys names the places a comment can point at on a line: "old:N" and
// "new:N".
export function lineKeys(line) {
  const keys = [];
  if (line.old) keys.push(`old:${line.old}`);
  if (line.new) keys.push(`new:${line.new}`);
  return keys;
}

// fullRows lists the lines of a whole-file diff, showing changes and wanted
// lines (a set of lineKeys) with their context, and any new-side lines inside a
// revealed [from, to] range.
export function fullRows(lines, revealed, wanted = new Set()) {
  const show = new Array(lines.length).fill(false);
  lines.forEach((line, i) => {
    if (line.t !== " " || lineKeys(line).some((k) => wanted.has(k))) {
      for (let j = Math.max(0, i - contextLines); j <= Math.min(lines.length - 1, i + contextLines); j++) show[j] = true;
    } else if (revealed.some(([from, to]) => line.new >= from && line.new <= to)) {
      show[i] = true;
    }
  });
  const rows = [];
  for (let i = 0; i < lines.length; i++) {
    if (show[i]) {
      rows.push({ line: lines[i] });
      continue;
    }
    let j = i;
    while (j + 1 < lines.length && !show[j + 1]) j++;
    rows.push({ gap: { from: lines[i].new, to: lines[j].new, count: j - i + 1 } });
    i = j;
  }
  return rows;
}

// splitRows pairs removed lines with added lines for the two column view.
export function splitRows(rows) {
  const out = [];
  let removed = [];
  let added = [];
  const flush = () => {
    for (let i = 0; i < Math.max(removed.length, added.length); i++) {
      out.push({ left: removed[i] || null, right: added[i] || null });
    }
    removed = [];
    added = [];
  };
  for (const row of rows) {
    const line = row.line;
    if (line && line.t === "-") {
      if (added.length) flush();
      removed.push(line);
    } else if (line && line.t === "+") {
      added.push(line);
    } else {
      flush();
      out.push(line ? { left: line, right: line } : row);
    }
  }
  flush();
  return out;
}
