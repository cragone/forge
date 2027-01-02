import { useEffect, useState } from "react";
import { getJSON, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";
import Loading from "../ui/Loading.jsx";
import { currentWeek, parseWeek, shiftWeek, weekLabel, weekRangeText } from "../week.js";

// Board shows a repo's kanban board: one column per list, the cards in each.
// It shows every card until filtered to one ISO week, or to cards with no date.
// The page reads the board from the API. Moving cards is not on this page yet.
export default function Board({ name }) {
  // "all", "unscheduled", or an ISO week as YYYY-Www.
  const [filter, setFilter] = useState("all");
  const [board, setBoard] = useState(null);
  const [error, setError] = useState("");

  const thisWeek = weekLabel(currentWeek());
  const nextWeek = weekLabel(shiftWeek(currentWeek(), 1));
  const week = parseWeek(filter);

  useEffect(() => {
    let live = true;
    setBoard(null);
    setError("");
    getJSON(repoPath(name, "board", filter === "all" ? undefined : { week: filter }))
      .then((b) => live && setBoard(b))
      .catch((e) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [name, filter]);

  const cardCount = board ? board.columns.reduce((n, col) => n + col.cards.length, 0) : 0;

  return (
    <section aria-labelledby="board-heading">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 my-4">
        <h2 id="board-heading" className="text-xl font-semibold">Board</h2>
        <div className="flex flex-wrap gap-1" role="group" aria-label="Filter cards by date">
          {[
            ["all", "All"],
            [thisWeek, "This week"],
            [nextWeek, "Next week"],
            ["unscheduled", "Unscheduled"],
          ].map(([value, label]) => (
            <Button key={label} pressed={filter === value} variant={filter === value ? "primary" : "default"} onClick={() => setFilter(value)}>
              {label}
            </Button>
          ))}
        </div>
        {/* Stepping through other weeks, once a week is chosen. */}
        {week && (
          <div className="flex items-center rounded-field border border-base-300">
            <Button ariaLabel="Previous week" onClick={() => setFilter(weekLabel(shiftWeek(week, -1)))}>
              ‹
            </Button>
            <span className="px-2 text-sm font-medium text-center min-w-48" aria-live="polite" title={filter}>
              {weekRangeText(week)}
            </span>
            <Button ariaLabel="Next week" onClick={() => setFilter(weekLabel(shiftWeek(week, 1)))}>
              ›
            </Button>
          </div>
        )}
        {board && <span className="text-sm opacity-60 sm:ml-auto">{cardCount === 1 ? "1 card" : `${cardCount} cards`}</span>}
      </div>
      {error && <Alert>{error}</Alert>}
      {!error && board === null && <Loading label="Loading board" />}
      {board && (
        // On a wide screen the columns share the width and fill the window,
        // and each one scrolls on its own. On a narrow one they stack.
        <div className="flex flex-col gap-3 md:flex-row md:overflow-x-auto md:h-[calc(100vh-16.5rem)] md:min-h-96">
          {board.columns.map((col) => (
            <div key={col.id} className="flex flex-col bg-base-200 rounded-box md:flex-1 md:min-w-60">
              <h3 className="flex items-center gap-2 px-3 py-2 font-semibold text-sm">
                {col.name}
                <span className="badge badge-sm badge-ghost">{col.cards.length}</span>
              </h3>
              <ul className="flex flex-col gap-2 px-2 pb-2 md:min-h-0 md:overflow-y-auto">
                {col.cards.map((card) => (
                  <Card key={card.id} card={card} />
                ))}
                {col.cards.length === 0 && (
                  <li className="rounded-field border border-dashed border-base-300 py-4 text-center text-sm opacity-50">
                    No cards
                  </li>
                )}
              </ul>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}

// dayText formats a YYYY-MM-DD date, e.g. "Fri 1 Jan".
function dayText(day) {
  return new Date(`${day}T00:00:00Z`).toLocaleDateString(undefined, {
    weekday: "short",
    day: "numeric",
    month: "short",
    timeZone: "UTC",
  });
}

function Card({ card }) {
  return (
    <li className="rounded-field border border-base-300 bg-base-100 p-3 shadow-xs">
      <p className="text-sm leading-snug break-words">{card.issue.title}</p>
      {card.issue.labels.length > 0 && (
        <div className="flex flex-wrap gap-1 mt-2">
          {card.issue.labels.map((l) => (
            <span key={l} className="badge badge-sm badge-soft badge-primary">{l}</span>
          ))}
        </div>
      )}
      <div className="flex justify-between gap-2 mt-2 text-xs opacity-60">
        <span>#{card.issue.number}</span>
        {card.scheduled_for && <time dateTime={card.scheduled_for}>{dayText(card.scheduled_for)}</time>}
      </div>
    </li>
  );
}
