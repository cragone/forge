// A small syntax highlighter for diffs. It colors comments, strings, numbers
// and keywords, one line at a time, carrying open comments and strings to the
// next line. It returns tokens; the page renders them as text, never as HTML.

const words = (s) => new Set(s.split(" "));

const languages = {
  go: {
    line: ["//"],
    block: [["/*", "*/", "com"], ["`", "`", "str"]],
    quotes: `"'`,
    keywords: words("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var nil true false iota"),
  },
  js: {
    line: ["//"],
    block: [["/*", "*/", "com"], ["`", "`", "str"]],
    quotes: `"'`,
    keywords: words("async await break case catch class const continue debugger default delete do else export extends false finally for from function if import in instanceof interface let new null of return static super switch this throw true try type typeof undefined var void while yield"),
  },
  nix: {
    line: ["#"],
    block: [["/*", "*/", "com"], ["''", "''", "str"]],
    quotes: `"`,
    keywords: words("assert else false if import in inherit let null or rec then true with"),
  },
  sql: {
    line: ["--"],
    block: [["/*", "*/", "com"]],
    quotes: `'`,
    anyCase: true,
    keywords: words("add all alter and as asc begin between by cascade check column commit constraint create default delete desc distinct drop exists foreign from group having in index inner insert into is join key left like limit not null on or order outer primary references returning select set table then to union unique update using values when where with"),
  },
  sh: {
    line: ["#"],
    block: [],
    quotes: `"'`,
    keywords: words("case do done elif else esac exit export fi for function if in local read return set shift then trap until while"),
  },
};

const byExtension = {
  go: "go",
  js: "js", jsx: "js", mjs: "js", cjs: "js", ts: "js", tsx: "js", json: "js",
  nix: "nix",
  sql: "sql",
  sh: "sh", bash: "sh",
};

const maxLineLength = 2000;

export function langFor(path) {
  const ext = path.slice(path.lastIndexOf(".") + 1).toLowerCase();
  return byExtension[ext] || null;
}

// highlightLine returns { tokens: [{ text, kind }], open }. Pass open back in
// for the following line. kind is "", "com", "str", "num" or "kw".
export function highlightLine(text, lang, open = null) {
  const spec = languages[lang];
  if (!spec || text.length > maxLineLength) return { tokens: [{ text, kind: "" }], open: null };
  const tokens = [];
  const push = (piece, kind) => {
    if (!piece) return;
    const last = tokens[tokens.length - 1];
    if (last && last.kind === kind) last.text += piece;
    else tokens.push({ text: piece, kind });
  };
  let i = 0;
  if (open) {
    const end = text.indexOf(open.end);
    if (end < 0) {
      push(text, open.kind);
      return { tokens, open };
    }
    i = end + open.end.length;
    push(text.slice(0, i), open.kind);
  }
  while (i < text.length) {
    const block = spec.block.find(([start]) => text.startsWith(start, i));
    if (block) {
      const [start, stop, kind] = block;
      const end = text.indexOf(stop, i + start.length);
      if (end < 0) {
        push(text.slice(i), kind);
        return { tokens, open: { end: stop, kind } };
      }
      push(text.slice(i, end + stop.length), kind);
      i = end + stop.length;
      continue;
    }
    // In a shell, "#" starts a comment only at the start of a word.
    if (spec.line.some((mark) => text.startsWith(mark, i)) && (lang !== "sh" || i === 0 || /\s/.test(text[i - 1]))) {
      push(text.slice(i), "com");
      break;
    }
    const c = text[i];
    if (spec.quotes.includes(c)) {
      let j = i + 1;
      while (j < text.length && text[j] !== c) j += text[j] === "\\" ? 2 : 1;
      push(text.slice(i, j + 1), "str");
      i = j + 1;
      continue;
    }
    const word = /[A-Za-z_$][A-Za-z0-9_$]*|\d[\w.]*/y;
    word.lastIndex = i;
    const m = word.exec(text);
    if (m) {
      const w = m[0];
      if (/^\d/.test(w)) push(w, "num");
      else push(w, spec.keywords.has(spec.anyCase ? w.toLowerCase() : w) ? "kw" : "");
      i += w.length;
      continue;
    }
    push(c, "");
    i += 1;
  }
  return { tokens, open: null };
}
