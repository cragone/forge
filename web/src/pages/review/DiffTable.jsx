import { Fragment } from "react";
import { splitRows } from "../../diff/rows.js";

const step = 20;

function Code({ line }) {
  if (!line) return null;
  return (
    <>
      {line.tokens.map((t, i) => (
        <span key={i} className={`${t.kind ? `tk-${t.kind}` : ""} ${t.changed ? "d-word" : ""}`}>{t.text}</span>
      ))}
      {line.no_newline && <span className="opacity-50 select-none" title="No newline at end of file"> ⊘</span>}
    </>
  );
}

const tone = (line) => (!line ? "d-none" : line.t === "+" ? "d-add" : line.t === "-" ? "d-del" : "");
const idOf = (line) => (line ? `${line.old || ""}:${line.new || ""}` : "");

// Gap stands for unchanged lines that are not shown, with ways to show them.
function Gap({ gap, columns, onReveal }) {
  const big = gap.count === null || gap.count > step;
  const button = "btn btn-ghost btn-xs min-h-11 lg:min-h-6";
  return (
    <tr className="bg-base-200">
      <td colSpan={columns} className="px-2 text-center font-sans">
        {big && (
          <>
            <button type="button" className={button} onClick={() => onReveal(gap.from, gap.from + step - 1)}>↓ {step} lines</button>
            {gap.to !== null && (
              <button type="button" className={button} onClick={() => onReveal(gap.to - step + 1, gap.to)}>↑ {step} lines</button>
            )}
          </>
        )}
        <button type="button" className={button} onClick={() => onReveal(gap.from, gap.to ?? Infinity)}>
          {gap.count === null ? "Show the rest" : `Show ${gap.count} hidden line${gap.count === 1 ? "" : "s"}`}
        </button>
      </td>
    </tr>
  );
}

// DiffTable draws the rows of one file, in one column or two. compact drops the
// second line number column, for narrow screens.
//
// pick says how lines are chosen for a comment: number(side, n) gives the
// props of a line number cell, code(side, n) of a code cell, and selected(side,
// n) marks the chosen lines. below(side, n) is what goes under a line.
export default function DiffTable({ rows, split, wrap, compact, onReveal, pick, below }) {
  const codeClass = `px-2 align-top ${wrap ? "whitespace-pre-wrap [overflow-wrap:anywhere]" : "whitespace-pre"}`;
  const columns = split ? 4 : compact ? 2 : 3;
  const chosen = (side, n) => (n && pick.selected(side, n) ? "d-picked" : "");

  const num = (side, n) => (
    <td className={`d-num ${chosen(side, n)}`} data-at={n ? `${side}:${n}` : undefined} {...(n ? pick.number(side, n) : {})}>
      {n ? <button type="button" className="d-pick" aria-label={`Comment on ${side === "old" ? "old " : ""}line ${n}`} onClick={(e) => e.detail === 0 && pick.keyboard(side, n)}>{n}</button> : null}
    </td>
  );
  const code = (line, side, n, extra = "") => (
    <td className={`${codeClass} ${extra} ${chosen(side, n)}`} data-sign={line && line.t !== " " ? line.t : ""} data-at={n ? `${side}:${n}` : undefined} {...(n ? pick.code(side, n) : {})}>
      <Code line={line} />
    </td>
  );
  // What hangs under a line. In a wide table that scrolls sideways it stays put.
  const holder = wrap ? "max-w-3xl px-2" : "sticky left-0 w-[calc(100vw-2rem)] max-w-3xl px-2";
  const under = (content, span) =>
    content ? (
      <td colSpan={span} className="align-top">
        <div className={holder}>{content}</div>
      </td>
    ) : (
      <td colSpan={span} />
    );

  return (
    <div className={wrap ? "" : "overflow-x-auto"}>
      <table className={`w-full border-collapse font-mono text-xs leading-5 sm:text-[13px] ${wrap ? "table-fixed" : ""}`}>
        <colgroup>
          {split ? (
            <>
              <col className="w-12" />
              <col />
              <col className="w-12" />
              <col />
            </>
          ) : (
            <>
              {!compact && <col className="w-12" />}
              <col className={compact ? "w-10" : "w-12"} />
              <col />
            </>
          )}
        </colgroup>
        <tbody>
          {(split ? splitRows(rows) : rows).map((row) => {
            if (row.gap) return <Gap key={`gap-${row.gap.from}`} gap={row.gap} columns={columns} onReveal={onReveal} />;
            if (split) {
              const { left, right } = row;
              const before = left && below("old", left.old);
              const after = right && below("new", right.new);
              return (
                <Fragment key={`${idOf(left)}|${idOf(right)}`}>
                  <tr>
                    {num("old", left?.old)}
                    {code(left, "old", left?.old, `${tone(left)} border-r border-base-300`)}
                    {num("new", right?.new)}
                    {code(right, "new", right?.new, tone(right))}
                  </tr>
                  {(before || after) && (
                    <tr>
                      {under(before, 2)}
                      {under(after, 2)}
                    </tr>
                  )}
                </Fragment>
              );
            }
            const { line } = row;
            const side = line.t === "-" ? "old" : "new";
            const n = side === "old" ? line.old : line.new;
            // A kept line can carry comments on either side.
            const before = line.t === "+" ? null : below("old", line.old);
            const after = line.t === "-" ? null : below("new", line.new);
            return (
              <Fragment key={idOf(line)}>
                <tr className={tone(line)}>
                  {!compact && num("old", line.old)}
                  {compact ? num(side, n) : num("new", line.new)}
                  {code(line, side, n, "d-sign")}
                </tr>
                {(before || after) && <tr>{under(<>{before}{after}</>, columns)}</tr>}
              </Fragment>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
