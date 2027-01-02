// Button is the shared button. variant picks the daisyUI style. Pass type
// "button" by default so a button inside a form does not submit it. pressed
// marks a toggle that is on or off.
export default function Button({ variant = "default", size = "sm", type = "button", disabled = false, onClick, children, ariaLabel, pressed }) {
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
      aria-pressed={pressed}
      className={`btn btn-${size} ${styles[variant] || styles.default}`}
    >
      {children}
    </button>
  );
}
