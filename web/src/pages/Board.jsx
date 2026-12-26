import { useEffect, useState } from "react";
import { getJSON, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Button from "../ui/Button.jsx";
import Loading from "../ui/Loading.jsx";
import { currentWeek, shiftWeek, weekLabel, weekRangeText } from "../week.js";

// Board shows a repo's kanban board: one column per list, the cards in each,
// filtered to one ISO week (or to unscheduled cards). The page reads the board
// from the API. Moving cards is not on this page yet.
export default function Board({ name }) {
  const [week, setWeek] = useState(currentWeek);
  const [unscheduled, setUnscheduled] = useState(false);
  const [board, setBoard] = useState(null);
  const [error, setError] = useState("");

  const query = unscheduled ? "unscheduled" : weekLabel(week);

  useEffect(() => {
    let live = true;
    setBoard(null);
    setError("");
    getJSON(repoPath(name, "board", { week: query }))
      .then((b) => live && setBoard(b))
      .catch((e) => live && setError(e.message));
    return () => {
      live = false;
    };
  }, [name, query]);

  return (
    <section aria-labelledby="board-heading">
      <div className="flex flex-wrap items-center gap-2 my-4">
        <h2 id="board-heading" className="text-xl font-semibold mr-auto">Board</h2>
        <Button ariaLabel="Previous week" disabled={unscheduled} onClick={() => setWeek((w) => shiftWeek(w, -1))}>
          Previous
        </Button>
        <span className="font-mono" aria-live="polite">
          {unscheduled ? "Unscheduled" : `${weekLabel(week)} (${weekRangeText(week)})`}
        </span>
        <Button ariaLabel="Next week" disabled={unscheduled} onClick={() => setWeek((w) => shiftWeek(w, 1))}>
          Next
        </Button>
        <Button variant="primary" onClick={() => { setUnscheduled(false); setWeek(currentWeek()); }}>
          This week
        </Button>
        <Button onClick={() => setUnscheduled((u) => !u)}>
          {unscheduled ? "Show weeks" : "Unscheduled"}
        </Button>
      </div>
      {error && <Alert>{error}</Alert>}
      {!error && board === null && <Loading label="Loading board" />}
      {board && (
        <div className="grid grid-cols-1 md:grid-cols-5 gap-3">
          {board.columns.map((col) => (
            <div key={col.id} className="bg-base-200 rounded-box p-2 min-h-24">
              <h3 className="font-semibold mb-2">
                {col.name} <span className="opacity-60 text-sm">({col.cards.length})</span>
              </h3>
              <ul className="flex flex-col gap-2">
                {col.cards.map((card) => (
                  <li key={card.id} className="card card-compact bg-base-100 shadow-sm">
                    <div className="card-body">
                      <p className="text-sm">
                        <span className="opacity-60">#{card.issue.number}</span> {card.issue.title}
                      </p>
                      {card.issue.labels.length > 0 && (
                        <div className="flex flex-wrap gap-1">
                          {card.issue.labels.map((l) => (
                            <span key={l} className="badge badge-sm">{l}</span>
                          ))}
                        </div>
                      )}
                      {card.scheduled_for && <p className="text-xs opacity-70">{card.scheduled_for}</p>}
                    </div>
                  </li>
                ))}
              </ul>
            </div>
          ))}
        </div>
      )}
    </section>
  );
}
