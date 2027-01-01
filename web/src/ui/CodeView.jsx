// CodeView shows text with a line number gutter. The numbers are a separate
// column, so selecting and copying the code leaves them out.
export default function CodeView({ lines }) {
  return (
    <div className="flex text-sm leading-6">
      <pre className="select-none text-right px-3 py-2 opacity-50 border-r border-base-300" aria-hidden="true">
        {lines.map((_, i) => i + 1).join("\n")}
      </pre>
      <pre className="overflow-x-auto flex-1 px-3 py-2">
        <code>{lines.join("\n")}</code>
      </pre>
    </div>
  );
}
