// tandem desktop helper for macOS (JXA). Reads one JSON event per line on
// stdin and posts CoreGraphics mouse/keyboard events. Coordinates are
// fractions of the main display; "code" is already a macOS virtual
// keycode (the Go side maps DOM codes). Needs Accessibility permission
// for the app that runs tandem; without it macOS silently drops events.
ObjC.import("Cocoa");
ObjC.import("CoreGraphics");
ObjC.import("ApplicationServices");

function run() {
  if (!$.AXIsProcessTrusted()) {
    $.NSFileHandle.fileHandleWithStandardError.writeData(
      $("tandem: grant Accessibility to your terminal app for desktop control\n").dataUsingEncoding($.NSUTF8StringEncoding));
  }
  const frame = $.NSScreen.mainScreen.frame;
  const W = frame.size.width, H = frame.size.height;
  const TAP = 0; // kCGHIDEventTap
  const flagsOf = (e) =>
    (e.shift ? 0x20000 : 0) | (e.ctrl ? 0x40000 : 0) | (e.alt ? 0x80000 : 0) | (e.meta ? 0x100000 : 0);
  // [down, up, dragged] event types per DOM button (0 left, 1 middle, 2 right)
  const types = [[1, 2, 6], [25, 26, 27], [3, 4, 7]];
  const cgButton = [0, 2, 1];
  const held = {};

  function post(ev) { if (ev) $.CGEventPost(TAP, ev); }
  function handle(e) {
    const p = { x: e.x * W, y: e.y * H };
    switch (e.t) {
      case "move": {
        const b = held[0] ? 0 : held[2] ? 2 : held[1] ? 1 : -1;
        post($.CGEventCreateMouseEvent(null, b < 0 ? 5 : types[b][2], p, b < 0 ? 0 : cgButton[b]));
        break;
      }
      case "down":
      case "up": {
        const down = e.t === "down";
        held[e.button] = down;
        post($.CGEventCreateMouseEvent(null, types[e.button][down ? 0 : 1], p, cgButton[e.button]));
        break;
      }
      case "wheel":
        post($.CGEventCreateScrollWheelEvent2(null, 0, 1, Math.round(-e.dy), 0, 0));
        break;
      case "key": {
        const ev = $.CGEventCreateKeyboardEvent(null, parseInt(e.code, 10), !!e.down);
        $.CGEventSetFlags(ev, flagsOf(e));
        post(ev);
        break;
      }
    }
  }

  const stdin = $.NSFileHandle.fileHandleWithStandardInput;
  let buf = "";
  for (;;) {
    const data = stdin.availableData;
    if (!data || Number(data.length) === 0) break; // tandem closed the pipe (bridged length is boxed)
    buf += $.NSString.alloc.initWithDataEncoding(data, $.NSUTF8StringEncoding).js;
    let i;
    while ((i = buf.indexOf("\n")) >= 0) {
      const line = buf.slice(0, i);
      buf = buf.slice(i + 1);
      try { handle(JSON.parse(line)); } catch (err) { /* drop a bad line, keep going */ }
    }
  }
}
