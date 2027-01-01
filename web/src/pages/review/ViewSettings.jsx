// ViewSettings holds the switches for how diffs look. Split view needs width,
// so a phone is not offered it. Its two columns always wrap.
export default function ViewSettings({ prefs, setPref, canSplit }) {
  const split = canSplit && prefs.split;
  const toggle = (name, label, forced = false) => (
    <label className="flex items-center gap-2 text-sm min-h-11 lg:min-h-7">
      <input type="checkbox" className="checkbox checkbox-sm" checked={forced || prefs[name]} disabled={forced} onChange={(e) => setPref(name, e.target.checked)} />
      {label}
    </label>
  );
  return (
    <fieldset className="flex flex-col">
      <legend className="sr-only">Diff view</legend>
      {canSplit && toggle("split", "Split view")}
      {toggle("wrap", "Wrap long lines", split)}
      {toggle("ignoreSpace", "Ignore whitespace")}
    </fieldset>
  );
}
