// Loading is the shared placeholder while a request is in flight.
export default function Loading({ label = "Loading" }) {
  return (
    <p className="opacity-70" aria-live="polite">
      <span className="loading loading-dots loading-sm align-middle" aria-hidden="true" /> {label}
    </p>
  );
}
