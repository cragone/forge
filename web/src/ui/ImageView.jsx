import { useState } from "react";
import Alert from "./Alert.jsx";

// ImageView shows one image, scaled down to fit, on a checked background so
// transparent parts are visible. Give it a key per src to reset its state.
export default function ImageView({ src, alt }) {
  const [failed, setFailed] = useState(false);
  const [size, setSize] = useState("");

  if (failed) {
    return (
      <div className="px-3">
        <Alert>This image could not be displayed. It may be damaged or over 8 MiB.</Alert>
      </div>
    );
  }
  return (
    <figure className="p-3 flex flex-col items-center gap-2">
      <img
        src={src}
        alt={alt}
        className="max-w-full h-auto bg-[repeating-conic-gradient(#8884_0_25%,transparent_0_50%)] bg-[length:16px_16px]"
        onLoad={(e) => setSize(`${e.target.naturalWidth} × ${e.target.naturalHeight}`)}
        onError={() => setFailed(true)}
      />
      <figcaption className="text-sm opacity-70">{size}</figcaption>
    </figure>
  );
}
