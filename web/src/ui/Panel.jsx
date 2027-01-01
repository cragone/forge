// Panel is a bordered box with a header bar above its content.
export default function Panel({ header, children }) {
  return (
    <div className="border border-base-300 rounded-box overflow-hidden">
      <div className="bg-base-200 border-b border-base-300 px-3 py-2 flex flex-wrap items-center justify-between gap-2">
        {header}
      </div>
      {children}
    </div>
  );
}
