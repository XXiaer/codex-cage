import test from "node:test";
import assert from "node:assert/strict";

// #1727: drives the vendored noVNC RFB through a real handshake and a Tight
// JPEG update over an in-memory channel. The DOM is just enough to count the
// pixels each canvas holds and every draw. The JPEG stays decoding until the
// test finishes it, as a WebView may after the viewer was hidden.
const canvases = [], draws = [], images = [];
const noop = () => {};

class FakeElement {
  constructor() { this.style = {}; this.children = []; this.parentNode = null; }
  appendChild(child) {
    child.parentNode?.removeChild(child);
    this.children.push(child);
    child.parentNode = this;
    return child;
  }
  removeChild(child) {
    const index = this.children.indexOf(child);
    if (index < 0) throw Object.assign(new Error("Not a child"), { name: "NotFoundError" });
    this.children.splice(index, 1);
    child.parentNode = null;
    return child;
  }
  contains(node) {
    for (; node; node = node.parentNode) if (node === this) return true;
    return false;
  }
  addEventListener() {}
  removeEventListener() {}
  focus() {}
  blur() {}
  getBoundingClientRect() { return { left: 0, top: 0, right: 640, bottom: 400, width: 640, height: 400 }; }
  get clientWidth() { return 640; }
  get clientHeight() { return 400; }
}

class FakeCanvas extends FakeElement {
  constructor() { super(); this.width = 0; this.height = 0; canvases.push(this); }
  getContext() {
    const canvas = this;
    return this.context ||= {
      drawImage(source) { draws.push({ canvas, source }); },
      putImageData() { draws.push({ canvas }); },
      fillRect() { draws.push({ canvas }); },
    };
  }
}

// An image the test finishes decoding, like a compressed frame still in flight.
class FakeImage extends EventTarget {
  constructor() { super(); this.complete = false; this.width = 0; this.height = 0; images.push(this); }
  decoded(width, height) {
    Object.assign(this, { complete: true, width, height });
    this.dispatchEvent(new Event(width ? "load" : "error"));
  }
}

const body = new FakeElement();
Object.assign(globalThis, {
  window: globalThis, isSecureContext: true, devicePixelRatio: 1,
  addEventListener: noop, removeEventListener: noop, requestAnimationFrame: noop,
  ResizeObserver: class { observe() {} disconnect() {} },
  // util/events.js creates one when it loads; Node has none.
  MutationObserver: class { observe() {} disconnect() {} },
  Image: FakeImage,
  document: {
    documentElement: {}, body, activeElement: null,
    createElement: tag => tag === "canvas" ? new FakeCanvas() : new FakeElement(),
    contains: node => body.contains(node),
    addEventListener: noop, removeEventListener: noop, getElementById: () => null,
  },
});
if (typeof navigator === "undefined") globalThis.navigator = { userAgent: "node", platform: "" };
// websock.js reads the ready state constants when it loads (Node 20 has no WebSocket).
globalThis.WebSocket ??= class { static CONNECTING = 0; static OPEN = 1; static CLOSING = 2; static CLOSED = 3; };
const Log = await import("../vendor/novnc/core/util/logging.js");
Log.initLogging("none");
const { default: RFB } = await import("../vendor/novnc/core/rfb.js");

// A raw channel with the properties noVNC checks. Like a WebSocket, it
// reports a close asynchronously, whichever side closed it.
class Channel {
  binaryType = ""; protocol = ""; readyState = "open";
  onerror = null; onmessage = null; onopen = null; onclose = null;
  sent = [];
  send(bytes) { this.sent.push(Uint8Array.from(bytes)); }
  close() {
    if (this.readyState === "closed") return;
    this.readyState = "closed";
    queueMicrotask(() => this.onclose?.({ code: 1000 }));
  }
  receive(bytes) { this.onmessage({ data: Uint8Array.from(bytes).buffer }); }
}

const WIDTH = 320, HEIGHT = 200;
const u16 = value => [value >> 8 & 255, value & 255];
const u32 = value => [value >>> 24 & 255, value >>> 16 & 255, value >>> 8 & 255, value & 255];
const ascii = text => [...text].map(c => c.charCodeAt(0));
const retained = list => list.filter(canvas => canvas.width * canvas.height > 0).map(canvas => `${canvas.width}x${canvas.height}`);
const closed = client => new Promise(resolve => client.addEventListener("disconnect", resolve));
const settle = () => new Promise(resolve => setImmediate(resolve));

// A pending H.264 frame as decoders/h264.js queues it (keep: the display
// closes it after drawing). finish() delivers the frame as the decoder does.
function videoFrame(ready) {
  const frame = { codedWidth: 2, codedHeight: 2, closes: 0, close() { this.closes++; } };
  const pending = { ready, frame: ready ? frame : null, keep: true };
  pending.promise = new Promise(resolve => { pending.resolve = resolve; });
  const finish = () => { pending.frame = frame; pending.ready = true; pending.resolve(); };
  return { pending, frame, finish };
}

function connect(container, options = {}) {
  const channel = new Channel(), first = canvases.length;
  const client = new RFB(container, channel, options);
  const viewer = { channel, client, frames: 0, connected: false, canvases: () => canvases.slice(first) };
  client.addEventListener("connect", () => { viewer.connected = true; });
  client.addEventListener("firstframe", () => { viewer.frames++; });
  channel.receive(ascii("RFB 003.008\n"));
  channel.receive([1, 1]); // One security type: None.
  channel.receive(u32(0)); // SecurityResult: OK.
  const name = ascii("Cage");
  channel.receive([...u16(WIDTH), ...u16(HEIGHT), 32, 24, 0, 1, ...u16(255), ...u16(255), ...u16(255),
    16, 8, 0, 0, 0, 0, ...u32(name.length), ...name]);
  assert.ok(viewer.connected, "the handshake did not complete");
  return viewer;
}

// A framebuffer update with one Tight JPEG rectangle covering the framebuffer.
const jpegUpdate = () => [0, 0, ...u16(1), ...u16(0), ...u16(0), ...u16(WIDTH), ...u16(HEIGHT), ...u32(7),
  0x90, 4, 0xff, 0xd8, 0xff, 0xd9];

// Sends the JPEG update; its image is left decoding.
function sendJpeg(channel) {
  channel.receive(jpegUpdate());
  const image = images.at(-1);
  assert.equal(image?.complete, false, "the JPEG did not reach the display");
  return image;
}

test("a paced viewer requests fresh pixels only after presenting the last update", async () => {
  const { channel, client } = connect(new FakeElement(), { cagePacedUpdates: true });
  const requests = () => channel.sent.filter(bytes => bytes[0] === 3);
  const encodings = channel.sent.find(bytes => bytes[0] === 2);
  const view = new DataView(encodings.buffer);
  const offers = Array.from({ length: view.getUint16(2) }, (_, i) => view.getInt32(4 + i * 4));
  assert.ok(!offers.includes(-313), "server must not stream unsolicited updates");
  assert.equal(requests().length, 1);
  const first = sendJpeg(channel);
  await settle();
  assert.equal(requests().length, 1, "a slow JPEG must not build up a frame backlog");
  first.decoded(WIDTH, HEIGHT);
  await settle();
  assert.deepEqual([...requests().at(1)], [3, 1, 0, 0, 0, 0, ...u16(WIDTH), ...u16(HEIGHT)]);
  const late = sendJpeg(channel);
  const done = closed(client);
  client.disconnect();
  await done;
  late.decoded(WIDTH, HEIGHT);
  await settle();
  assert.equal(requests().length, 2, "teardown cannot request more work");
});

test("a background viewer pauses after its outstanding frame and resumes exactly once", async () => {
  const { channel, client } = connect(new FakeElement(), { cagePacedUpdates: true });
  const requests = () => channel.sent.filter(bytes => bytes[0] === 3).length;
  const image = sendJpeg(channel);
  client.cagePaused = true;
  image.decoded(WIDTH, HEIGHT);
  await settle();
  assert.equal(requests(), 1);
  client.cagePaused = false;
  client.cagePaused = true;
  client.cagePaused = false;
  assert.equal(requests(), 2);
  sendJpeg(channel).decoded(WIDTH, HEIGHT);
  await settle();
  assert.equal(requests(), 3);
  client.disconnect();
});

test("a disconnected viewer releases its framebuffer canvases and ignores a JPEG still decoding (#1727)", async () => {
  for (const cageBrowserDisplay of [false, true]) {
    for (const cause of ["hidden pane", "server close"]) {
      const label = `${cageBrowserDisplay ? "browser" : "desktop"} display, ${cause}`;
      const container = new FakeElement();
      const viewer = connect(container, { cageBrowserDisplay });
      const decoding = sendJpeg(viewer.channel);
      const owned = viewer.canvases();
      // The visible canvas and the backbuffer each hold the whole framebuffer.
      assert.deepEqual(retained(owned), [`${WIDTH}x${HEIGHT}`, `${WIDTH}x${HEIGHT}`], label);

      const done = closed(viewer.client);
      if (cause === "hidden pane") {
        // The pane's cleanup may run twice before the socket has closed.
        viewer.client.disconnect();
        viewer.client.disconnect();
      } else {
        viewer.channel.close();
      }
      await done;
      assert.equal(container.children.length, 0, label);
      assert.deepEqual(retained(owned), [], `${label}: the closed viewer still holds its framebuffer`);

      const mark = draws.length;
      decoding.decoded(WIDTH, HEIGHT);
      assert.equal(draws.length - mark, 0, `${label}: a late JPEG was drawn into the closed viewer`);
      assert.equal(viewer.frames, 0, label);

      // A later cleanup of an already closed viewer changes nothing.
      viewer.client.disconnect();
      assert.deepEqual(retained(owned), [], label);
    }
  }
});

test("a reconnect in the same pane is untouched by the old viewer's late JPEG and still gets its first frame", async () => {
  const container = new FakeElement();
  const old = connect(container);
  const late = sendJpeg(old.channel);
  const done = closed(old.client);
  old.client.disconnect();
  await done;
  const oldCanvases = old.canvases();

  const next = connect(container);
  const current = sendJpeg(next.channel);
  const mark = draws.length;
  late.decoded(WIDTH, HEIGHT);
  assert.equal(draws.slice(mark).filter(draw => oldCanvases.includes(draw.canvas)).length, 0,
    "the old viewer drew a JPEG that finished after it disconnected");
  assert.equal(draws.length, mark, "a JPEG of the old connection was drawn");
  assert.equal(next.frames, 0, "the old viewer's JPEG produced the new viewer's first frame");

  current.decoded(WIDTH, HEIGHT);
  assert.equal(container.children.length, 1);
  const visible = container.children[0].children[0];
  const owned = next.canvases();
  assert.ok(owned.includes(visible));
  assert.ok(draws.slice(mark).some(draw => draw.canvas === visible && owned.includes(draw.source)),
    "the new viewer did not present its frame");
  assert.equal(next.frames, 1);
  assert.equal(old.frames, 0);
  assert.deepEqual(retained([visible]), [`${WIDTH}x${HEIGHT}`]);

  const finished = closed(next.client);
  next.client.disconnect();
  await finished;
  assert.deepEqual(retained(owned), []);
});

test("video frames queued at a disconnect are closed once and the waiting flush ends without resuming old messages", async () => {
  for (const ahead of ["video frame", "JPEG"]) {
    const label = `${ahead} at the head of the queue`;
    const viewer = connect(new FakeElement());
    const display = viewer.client._display;

    // Connected: a ready frame and one finished later are drawn and closed once.
    const shown = [videoFrame(true), videoFrame(false)];
    for (const { pending } of shown) display.videoFrame(0, 0, 2, 2, pending);
    shown[1].finish();
    await settle();
    assert.deepEqual(shown.map(({ frame }) => frame.closes), [1, 1], label);
    assert.ok(shown.every(({ frame }) => draws.some(draw => draw.source === frame)), label);
    assert.equal(display.pending(), false, label);

    const jpeg = ahead === "JPEG" ? sendJpeg(viewer.channel) : null;
    const late = videoFrame(false), waiting = videoFrame(true);
    display.videoFrame(0, 0, 2, 2, late.pending);
    display.videoFrame(0, 0, 2, 2, waiting.pending);
    // rfb.js resumes reading through this method once its flush ends; the
    // socket's own handler stays the original.
    let resumed = 0;
    viewer.client._handleMessage = () => { resumed++; };
    const decodedImages = images.length;
    viewer.channel.receive(jpegUpdate());
    assert.equal(images.length, decodedImages, `${label}: the next update did not wait for the queue`);
    const flushed = display.flush().then(() => "ended");

    const owned = viewer.canvases(), mark = draws.length;
    const done = closed(viewer.client);
    viewer.client.disconnect();
    await done;
    assert.equal(await Promise.race([flushed, settle().then(() => "pending")]), "ended",
      `${label}: the flush never ended`);
    assert.equal(waiting.frame.closes, 1, `${label}: a ready, undrawn frame was left open`);
    assert.equal(late.frame.closes, 0, label);

    late.finish();
    jpeg?.decoded(WIDTH, HEIGHT);
    await settle();
    assert.equal(late.frame.closes, 1, `${label}: a frame decoded after the disconnect was not closed exactly once`);
    assert.equal(waiting.frame.closes, 1, label);
    assert.equal(draws.length, mark, `${label}: the closed viewer drew again`);
    assert.equal(resumed, 0, `${label}: old messages were read after the disconnect`);
    assert.deepEqual(retained(owned), [], label);
  }
});

test("compressed frames release their image URLs after painting and on disconnect", async t => {
  const active = new Set();
  t.mock.method(URL, "createObjectURL", blob => {
    assert.equal(blob.type, "image/jpeg");
    const url = "blob:frame-" + images.length;
    active.add(url);
    return url;
  });
  t.mock.method(URL, "revokeObjectURL", url => assert.ok(active.delete(url), "URL released twice"));
  const viewer = connect(new FakeElement());
  const first = sendJpeg(viewer.channel);
  assert.ok(active.has(first.src), "a live frame should use a disposable image URL");
  first.decoded(WIDTH, HEIGHT);
  assert.equal(viewer.frames, 1);
  assert.equal(active.size, 0);
  const pending = sendJpeg(viewer.channel);
  assert.equal(active.size, 1);
  const done = closed(viewer.client);
  viewer.client.disconnect();
  await done;
  pending.decoded(WIDTH, HEIGHT);
  assert.equal(active.size, 0);
  for (const width of [0, WIDTH - 1]) {
    const broken = connect(new FakeElement(), { cageBrowserDisplay: true });
    const bad = sendJpeg(broken.channel);
    const flushed = broken.client._display.flush().then(() => true);
    const disconnected = closed(broken.client);
    bad.decoded(width, HEIGHT);
    assert.equal(active.size, 0, "a failed decode retained the frame");
    await disconnected;
    assert.equal(await Promise.race([flushed, settle()]), true);
    assert.equal(broken.frames, 0, "a corrupt frame was presented");
  }
});
