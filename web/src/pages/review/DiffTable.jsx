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
export default function DiffTable({ rows, split, wrap, compact, onReveal }) {
  const codeClass = `px-2 align-top ${wrap ? "whitespace-pre-wrap [overflow-wrap:anywhere]" : "whitespace-pre"}`;
  const num = (n) => <td className="d-num">{n}</td>;
  const columns = split ? 4 : compact ? 2 : 3;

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
          {(split ? splitRows(rows) : rows).map((row, i) => {
            if (row.gap) return <Gap key={`gap-${row.gap.from}`} gap={row.gap} columns={columns} onReveal={onReveal} />;
            if (split) {
              const { left, right } = row;
              return (
                <tr key={i}>
                  {num(left?.old)}
                  <td className={`${codeClass} ${tone(left)} border-r border-base-300`} data-sign={left && left.t !== " " ? left.t : ""}>
                    <Code line={left} />
                  </td>
                  {num(right?.new)}
                  <td className={`${codeClass} ${tone(right)}`} data-sign={right && right.t !== " " ? right.t : ""}>
                    <Code line={right} />
                  </td>
                </tr>
              );
            }
            const { line } = row;
            return (
              <tr key={i} className={tone(line)}>
                {!compact && num(line.old)}
                {num(compact ? line.new || line.old : line.new)}
                <td className={`${codeClass} d-sign`} data-sign={line.t !== " " ? line.t : ""}>
                  <Code line={line} />
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
