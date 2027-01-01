// Word level differences between a removed line and the line that replaced it.

const maxCells = 60000;

function split(text) {
  return text.match(/[A-Za-z0-9_]+|\s+|[^A-Za-z0-9_\s]/gu) || [];
}

// changedRanges returns the [start, end) character ranges that differ in each
// line, or null when marking them would not help: the lines are very long, or
// have little in common.
export function changedRanges(before, after) {
  const a = split(before);
  const b = split(after);
  if (!a.length || !b.length || a.length * b.length > maxCells) return null;
  // table[i][j] is the length of the common subsequence of a[i:] and b[j:].
  const table = Array.from({ length: a.length + 1 }, () => new Uint16Array(b.length + 1));
  for (let i = a.length - 1; i >= 0; i--) {
    for (let j = b.length - 1; j >= 0; j--) {
      table[i][j] = a[i] === b[j] ? table[i + 1][j + 1] + 1 : Math.max(table[i + 1][j], table[i][j + 1]);
    }
  }
  const keptA = new Array(a.length).fill(false);
  const keptB = new Array(b.length).fill(false);
  let common = 0;
  for (let i = 0, j = 0; i < a.length && j < b.length; ) {
    if (a[i] === b[j]) {
      keptA[i] = keptB[j] = true;
      if (a[i].trim()) common += a[i].length;
      i++;
      j++;
    } else if (table[i + 1][j] >= table[i][j + 1]) i++;
    else j++;
  }
  const solid = (s) => s.replace(/\s/g, "").length;
  if (common * 3 < Math.max(solid(before), solid(after))) return null;
  return [ranges(a, keptA), ranges(b, keptB)];
}

function ranges(parts, kept) {
  const out = [];
  let at = 0;
  parts.forEach((part, i) => {
    if (!kept[i]) {
      const last = out[out.length - 1];
      if (last && last[1] === at) last[1] += part.length;
      else out.push([at, at + part.length]);
    }
    at += part.length;
  });
  return out;
}

// markRanges cuts syntax tokens at the range edges and flags the pieces inside.
export function markRanges(tokens, marks) {
  if (!marks || !marks.length) return tokens;
  const out = [];
  let at = 0;
  for (const token of tokens) {
    const end = at + token.text.length;
    let from = at;
    for (const [start, stop] of marks) {
      if (stop <= from || start >= end) continue;
      if (start > from) out.push({ ...token, text: token.text.slice(from - at, start - at) });
      const to = Math.min(stop, end);
      out.push({ ...token, text: token.text.slice(Math.max(start, from) - at, to - at), changed: true });
      from = to;
    }
    if (from < end) out.push({ ...token, text: token.text.slice(from - at) });
    at = end;
  }
  return out;
}
