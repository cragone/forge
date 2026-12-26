// Alert shows an error or a status message. role "alert" makes screen
// readers announce it when it appears.
export default function Alert({ kind = "error", children }) {
  const style = kind === "error" ? "alert alert-error" : "alert alert-info";
  return (
    <div role="alert" className={`${style} my-4`}>
      <span>{children}</span>
    </div>
  );
}
