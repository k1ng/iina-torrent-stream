const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const test = require("node:test");
const ts = require("typescript");

// Drive the actual menu callback and player on_load hooks across the two
// isolated IINA JS contexts. Subtitles occupy torrent indexes but no M3U slots.
test("history loads the season playlist and seeks only the saved episode", async () => {
  const entry = {
    fileIndex: 3,
    infohash: "b".repeat(40),
    source: "magnet:?dn=season",
    title: "Show · S01E02",
    position: 27,
    duration: 3600,
    updated: 1,
  };
  const files = ["cover.jpg", "E01.mkv", "E01.srt", "E02.mkv", "E03.mkv"].map(
    (path, index) => ({ path, index, isVideo: path.endsWith(".mkv") }),
  );
  const port = 4567;
  const base = "http://127.0.0.1:" + port;
  const playlistURL = base + "/play?source=" + encodeURIComponent(entry.source);
  let path;
  const hooks = {};
  const messages = {};
  const menuItems = [];
  const options = [];
  const iina = {
    preferences: { get: () => JSON.stringify([entry]) },
    menu: {
      removeAllItems() {
        menuItems.length = 0;
      },
      item(title, action) {
        return {
          title,
          action,
          children: [],
          addSubMenuItem(x) {
            this.children.push(x);
          },
        };
      },
      addItem(x) {
        menuItems.push(x);
      },
    },
    global: {
      onMessage: (name, fn) => {
        messages[name] = fn;
      },
      createPlayerInstance: () => 1,
      postMessage: (_, name, data) => messages[name](data),
    },
    event: { on() {} },
    core: {
      window: { loaded: false },
      open: (url) => {
        path = url;
        hooks.on_load();
      },
    },
    mpv: {
      addHook: (name, _, fn) => {
        hooks[name] = fn;
      },
      getString: () => path,
      set: (k, v) => {
        if (k.startsWith("file-local-options/")) options.push([k, v]);
      },
    },
    standaloneWindow: {
      setProperty() {},
      setFrame() {},
      loadFile() {},
      onMessage() {},
      open() {},
      postMessage() {},
    },
    utils: {
      ask(message) {
        assert.fail(message);
      },
    },
  };
  const modules = {
    "./history": require("../.test-dist/history"),
    "./plugin-logic": require("../.test-dist/plugin-logic"),
    "./util": { onPluginQueue: (fn) => fn(), errorMessage: String },
    "./log": { diag() {}, resetDiagLog() {} },
    "./daemon": {
      ensureRunning: async () => port,
      addTorrent: async () => ({ infohash: entry.infohash, files }),
      getStatus: async () => null,
      playURL: () => playlistURL,
    },
    "./options": { opt: { demuxerMaxBytesMiB: 256 } },
    "./torrent": {
      videoFiles: (info) => info.files.filter((f) => f.isVideo),
      isTorrentSource: () => false,
    },
  };
  for (const name of ["index", "global"]) {
    const js = ts.transpileModule(
      fs.readFileSync("src/" + name + ".ts", "utf8"),
      {
        compilerOptions: {
          target: ts.ScriptTarget.ES2020,
          module: ts.ModuleKind.CommonJS,
        },
      },
    ).outputText;
    vm.runInNewContext(js, {
      iina,
      exports: {},
      require: (k) => modules[k],
      setTimeout() {},
      setInterval() {},
    });
  }
  menuItems.find((x) => x.title === "Watch History").children[0].action();
  await new Promise((resolve) => setImmediate(resolve));
  assert.equal(path, playlistURL);
  for (const index of [3, 4, 3]) {
    path =
      base +
      "/stream/" +
      entry.infohash +
      "/" +
      index +
      "/episode.mkv?token=test";
    hooks.on_load();
  }
  assert.deepEqual(options, [
    ["file-local-options/playlist-start", "1"],
    ["file-local-options/start", "27"],
  ]);
});
