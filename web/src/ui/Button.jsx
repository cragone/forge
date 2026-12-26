// Button is the shared button. variant picks the daisyUI style. Pass type
// "button" by default so a button inside a form does not submit it.
export default function Button({ variant = "default", size = "sm", type = "button", disabled = false, onClick, children, ariaLabel }) {
  const styles = {
    default: "btn-ghost",
    primary: "btn-primary",
  };
  return (
    <button
      type={type}
      disabled={disabled}
      onClick={onClick}
      aria-label={ariaLabel}
      className={`btn btn-${size} ${styles[variant] || styles.default}`}
    >
      {children}
    </button>
  );
}
