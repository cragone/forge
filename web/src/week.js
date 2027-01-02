// ISO week helpers. Weeks run Monday to Sunday. All dates are handled in UTC
// as day numbers, so local time zones and DST do not shift a week.

const DAY = 24 * 60 * 60 * 1000;

// isoWeekOf returns the ISO { year, week } that a UTC date falls in.
export function isoWeekOf(date) {
  const d = new Date(Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate()));
  const dayNum = (d.getUTCDay() + 6) % 7; // Monday = 0
  d.setUTCDate(d.getUTCDate() - dayNum + 3); // the Thursday of this week
  const year = d.getUTCFullYear();
  const jan4 = new Date(Date.UTC(year, 0, 4));
  const week = 1 + Math.round(((d - jan4) / DAY - 3 + ((jan4.getUTCDay() + 6) % 7)) / 7);
  return { year, week };
}

// weekLabel formats { year, week } as YYYY-Www.
export function weekLabel({ year, week }) {
  return `${year}-W${String(week).padStart(2, "0")}`;
}

// parseWeek reads YYYY-Www back into { year, week }, or null.
export function parseWeek(label) {
  const m = label.match(/^(\d{4})-W(\d{2})$/);
  return m ? { year: Number(m[1]), week: Number(m[2]) } : null;
}

// mondayOf returns the Monday (UTC) that starts an ISO week.
export function mondayOf({ year, week }) {
  const jan4 = Date.UTC(year, 0, 4);
  const dow = (new Date(jan4).getUTCDay() + 6) % 7;
  return new Date(jan4 - dow * DAY + (week - 1) * 7 * DAY);
}

// shiftWeek moves an ISO week by n weeks.
export function shiftWeek(wk, n) {
  const monday = mondayOf(wk);
  return isoWeekOf(new Date(monday.getTime() + n * 7 * DAY));
}

// weekRangeText formats the Monday to Sunday span of a week, e.g. "4 Jan to 10 Jan 2027".
export function weekRangeText(wk) {
  const mon = mondayOf(wk);
  const sun = new Date(mon.getTime() + 6 * DAY);
  const fmt = (d) => d.toLocaleDateString(undefined, { day: "numeric", month: "short", timeZone: "UTC" });
  return `${fmt(mon)} to ${fmt(sun)} ${sun.getUTCFullYear()}`;
}

// currentWeek is the ISO week of today, in local time.
export function currentWeek() {
  const now = new Date();
  return isoWeekOf(new Date(Date.UTC(now.getFullYear(), now.getMonth(), now.getDate())));
}
