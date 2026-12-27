import { useEffect, useState } from "react";
import { getJSON, repoPath } from "../api.js";
import Alert from "../ui/Alert.jsx";
import Loading from "../ui/Loading.jsx";

// sandbox for an embedded page. The page is cross-origin to forge, so:
//   allow-scripts       the page is an app and needs JavaScript.
//   allow-same-origin   gives the page its own origin again, so its cookies and
//                       storage (for its own sign-in) work. It grants no access
//                       to forge: the page's origin is not forge's.
// Nothing else is allowed: no forms, popups, top navigation or downloads.
const SANDBOX = "allow-scripts allow-same-origin";

// Runners lists the repo's embeds. Each is an external page shown in its own
// frame. Forge does not read from the page or call it.
export default function Runners({ name }) {
  const [embeds, setEmbeds] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    setEmbeds(null);
    setError("");
    getJSON(repoPath(name, "embeds"))
      .then(setEmbeds)
      .catch((e) => setError(e.message));
  }, [name]);

  if (error) return <Alert>{error}</Alert>;
  if (embeds === null) return <Loading label="Loading runners" />;
  if (embeds.length === 0) return <p className="opacity-70">No runners are embedded in this repo.</p>;
  return (
    <div className="space-y-8">
      {embeds.map((e) => (
        <EmbedFrame key={e.id} embed={e} />
      ))}
    </div>
  );
}

// isHTTPS reports whether raw parses as an https URL.
function isHTTPS(raw) {
  try {
    return new URL(raw).protocol === "https:";
  } catch {
    return false;
  }
}

function EmbedFrame({ embed }) {
  return (
    <section>
      <div className="flex items-center justify-between gap-4 mb-2">
        <h2 className="text-lg font-semibold">{embed.title}</h2>
        <a href={embed.url} target="_blank" rel="noopener noreferrer" className="link text-sm">
          Open in new tab
        </a>
      </div>
      {isHTTPS(embed.url) ? (
        <iframe
          title={embed.title}
          src={embed.url}
          sandbox={SANDBOX}
          referrerPolicy="strict-origin-when-cross-origin"
          loading="lazy"
          className="w-full h-[480px] rounded-box border border-base-300"
        />
      ) : (
        <Alert>This embed URL is not https, so it is not shown.</Alert>
      )}
    </section>
  );
}
