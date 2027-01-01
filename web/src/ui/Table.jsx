// Table renders rows from a list. columns is [{ header, cell(row) }]. Cells
// return React nodes, so text is always escaped. hover highlights the row
// under the pointer.
export default function Table({ columns, rows, rowKey, empty = "Nothing here.", hover = false }) {
  if (rows.length === 0) {
    return <p className="opacity-70">{empty}</p>;
  }
  return (
    <div className="overflow-x-auto">
      <table className="table table-sm">
        <thead>
          <tr>
            {columns.map((c) => (
              <th key={c.header}>{c.header}</th>
            ))}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, i) => (
            <tr key={rowKey ? rowKey(row) : i} className={hover ? "hover:bg-base-200" : undefined}>
              {columns.map((c) => (
                <td key={c.header}>{c.cell(row)}</td>
              ))}
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
