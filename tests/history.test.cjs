const assert = require("node:assert/strict");
const test = require("node:test");
const {
  entryId,
  playbackIndex,
  readHistory,
  recordEntry,
  watchTitle,
} = require("../.test-dist/history.js");

const hash = "ab".repeat(20);
const source = "magnet:?xt=urn:btih:" + hash + "&dn=Show";
const entry = {
  infohash: hash,
  fileIndex: 3,
  source,
  title: "Show · S01E02",
  position: 23,
  duration: 60,
  updated: 100,
};

test("names films and episodes from release, file and pack metadata", () => {
  assert.equal(watchTitle("Arrival.2016.1080p.BluRay.mkv", ""), "Arrival 2016");
  assert.equal(
    watchTitle("Season 1/Тьма.S01E02.1080p.mkv", ""),
    "Тьма · S01E02",
  );
  assert.equal(
    watchTitle("S01E02.mkv", "Тьма.Season.1.1080p"),
    "Тьма · S01E02",
  );
  assert.equal(
    watchTitle("The.Show.1x02.The.Road.WEB-DL.mp4", ""),
    "The Show · S01E02 · The Road",
  );
});

test("bookmarks for separate episodes survive a restart; older events cannot regress the same file", () => {
  const other = { ...entry, fileIndex: 6, updated: 200 };
  let list = recordEntry(recordEntry([], entry), other);
  list = recordEntry(list, { ...entry, position: 12, updated: 300 });
  list = recordEntry(list, entry);
  assert.deepEqual(
    readHistory(JSON.stringify(list)).map((e) => [entryId(e), e.position]),
    [
      [hash + "/3", 12],
      [hash + "/6", 23],
    ],
  );
});

test("corrupt records and daemon playback URLs are excluded", () => {
  assert.deepEqual(readHistory("{}"), []);
  assert.deepEqual(readHistory("bad"), []);
  assert.deepEqual(
    readHistory(
      JSON.stringify([
        null,
        { ...entry, position: -1 },
        { ...entry, source: "http://127.0.0.1:41/play?source=a&token=test" },
        entry,
      ]),
    ),
    [entry],
  );
});

test("history evicts the oldest played file", () => {
  let list = [];
  for (let n = 0; n < 55; n++)
    list = recordEntry(list, { ...entry, updated: n + 1, fileIndex: n });
  assert.equal(list.length, 50);
  assert.equal(list[0].fileIndex, 54);
  assert.equal(list[49].fileIndex, 5);
});

test("attributes progress only to the active torrent, including in-place and single-video loads", () => {
  const index = (path) => playbackIndex(path, source, 4123, hash, 1);
  const base = "http://127.0.0.1:4123";
  assert.equal(index(source), 1);
  assert.equal(
    index(base + "/play?source=" + encodeURIComponent(source) + "&token=test"),
    1,
  );
  assert.equal(
    index(base + "/stream/" + hash + "/8/episode.mkv?token=test"),
    8,
  );
  for (const path of [
    "file:///tmp/video.mkv",
    base + "/stream/" + "b".repeat(40) + "/8",
    base + "/play?source=other&token=test",
    base.replace("4123", "4124") + "/stream/" + hash + "/8",
  ]) {
    assert.equal(index(path), null);
  }
});
