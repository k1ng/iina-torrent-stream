// A bookmark is tied to an immutable file in a torrent. Only the original
// source is durable: daemon ports and capability tokens change on restart.
export interface WatchEntry {
  infohash: string;
  fileIndex: number;
  source: string;
  title: string;
  position: number;
  duration: number;
  updated: number;
}

export function entryId(entry: WatchEntry): string {
  return entry.infohash + "/" + entry.fileIndex;
}

export function validEntry(e: any): e is WatchEntry {
  return (
    !!e &&
    typeof e.infohash === "string" &&
    /^[a-f0-9]{40}$/i.test(e.infohash) &&
    Number.isSafeInteger(e.fileIndex) &&
    e.fileIndex >= 0 &&
    typeof e.source === "string" &&
    !!e.source &&
    !/^http:\/\/127\.0\.0\.1:\d+\/(play|stream)[/?]/i.test(e.source) &&
    typeof e.title === "string" &&
    !!e.title &&
    Number.isFinite(e.position) &&
    e.position >= 0 &&
    Number.isFinite(e.duration) &&
    e.duration > 0 &&
    e.position <= e.duration &&
    Number.isFinite(e.updated) &&
    e.updated > 0
  );
}

export function readHistory(value: unknown): WatchEntry[] {
  if (typeof value !== "string") return [];
  try {
    const entries = JSON.parse(value);
    return Array.isArray(entries)
      ? entries.filter(validEntry).slice(0, 50)
      : [];
  } catch {
    return [];
  }
}

export function recordEntry(
  entries: WatchEntry[],
  entry: WatchEntry,
): WatchEntry[] {
  const id = entryId(entry);
  const previous = entries.find((e) => entryId(e) === id);
  if (previous && previous.updated > entry.updated) return entries;
  return [entry, ...entries.filter((e) => entryId(e) !== id)]
    .sort((a, b) => b.updated - a.updated)
    .slice(0, 50);
}

export function playbackIndex(
  path: string,
  source: string,
  port: number,
  infohash: string,
  primary: number,
): number | null {
  // With on_load interception mpv's path can remain the original magnet.
  if (path === source) return primary;
  const base = "http://127.0.0.1:" + port;
  if (
    path.startsWith(base + "/play?source=" + encodeURIComponent(source) + "&")
  )
    return primary;
  const prefix = base + "/stream/" + infohash + "/";
  if (!path.startsWith(prefix)) return null;
  const index = /^(\d+)(?:[/?]|$)/.exec(path.slice(prefix.length));
  return index ? Number(index[1]) : null;
}

function cleanName(name: string): string {
  const base = name
    .replace(/\.(?:mkv|mp4|avi|mov|m4v|ts|webm|wmv|mpg|mpeg)$/i, "")
    .replace(/[._]+/g, " ")
    .trim();
  return (
    base
      .replace(
        /[\s[(\-]+(?:\d{3,4}[pi]|2160p|4k|uhd|blu[ -]?ray|web[ -]?(?:dl|rip)|b[dr]rip|hdtv|remux|x26[45]|h26[45]|hevc)\b.*$/i,
        "",
      )
      .trim() || base
  );
}

export function watchTitle(path: string, torrentName: string): string {
  const basename = path.split("/").pop() || "";
  const name = cleanName(basename);
  const episode = /\b(?:S(\d{1,2})\s*E(\d{1,3})|(\d{1,2})x(\d{1,3}))\b/i.exec(
    name,
  );
  if (!episode) {
    const collection = cleanName(torrentName);
    // Some packs name files just "02.mkv" or "Episode 2.mkv".
    const number = /^(?:(?:episode|ep|серия)\s*)?(\d{1,3})$/i.exec(name);
    if (number && collection && collection !== name)
      return collection + " · Episode " + Number(number[1]);
    return name || collection || basename;
  }
  const series =
    name
      .slice(0, episode.index)
      .trim()
      .replace(/\s*[-–]\s*$/, "") ||
    cleanName(torrentName).replace(/[\s-]+S(?:eason\s*)?\d+\b.*$/i, "");
  const code =
    "S" +
    (episode[1] || episode[3]).padStart(2, "0") +
    "E" +
    (episode[2] || episode[4]).padStart(2, "0");
  const subtitle = name
    .slice(episode.index + episode[0].length)
    .replace(/^[\s-]+/, "");
  return [series, code, subtitle].filter(Boolean).join(" · ");
}
