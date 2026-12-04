import { describe, it, expect, vi, beforeEach, afterEach } from "vitest";
import { WebTTY, msgResizeTerminal, type Terminal as WebTTYTerminal, type Connection } from "../webtty";
import { GoTTYXterm } from "../xterm";

vi.mock("@xterm/xterm", () => {
  return {
    Terminal: class {
      cols = 80;
      rows = 24;
      options: Record<string, unknown> = {};
      unicode = { activeVersion: "6" };
      textarea = document.createElement("textarea");
      parser = { registerOscHandler: vi.fn() };
      loadAddon = vi.fn();
      open = vi.fn();
      focus = vi.fn();
      blur = vi.fn();
      clear = vi.fn();
      dispose = vi.fn();
      scrollToBottom = vi.fn();
      write = vi.fn();
      attachCustomKeyEventHandler = vi.fn();
      onData = vi.fn(() => ({ dispose: vi.fn() }));
      onResize = vi.fn(() => ({ dispose: vi.fn() }));
    },
  };
});

const fitSpy = vi.fn();
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit = fitSpy;
  },
}));
vi.mock("@xterm/addon-unicode11", () => ({ Unicode11Addon: class {} }));
vi.mock("@xterm/addon-web-links", () => ({ WebLinksAddon: class {} }));
vi.mock("@xterm/addon-image", () => ({ ImageAddon: class {} }));
vi.mock("@xterm/addon-webgl", () => ({ WebglAddon: class {} }));

describe("GoTTYXterm resize guards and cleanup", () => {
  beforeEach(() => {
    fitSpy.mockClear();
    vi.useFakeTimers();
  });

  afterEach(() => {
    vi.useRealTimers();
  });

  it("skips fit/refit when container has zero layout size and removes window resize listener on close", () => {
    const elem = document.createElement("div");
    document.body.appendChild(elem);

    // Zero clientWidth/clientHeight (e.g. unlaid-out / display:none container)
    Object.defineProperty(elem, "clientWidth", { value: 0, configurable: true });
    Object.defineProperty(elem, "clientHeight", { value: 0, configurable: true });

    const xterm = new GoTTYXterm(elem);
    expect(fitSpy).not.toHaveBeenCalled();

    xterm.fit();
    xterm.refit();
    expect(fitSpy).not.toHaveBeenCalled();

    // Give container real pixel dimensions and fire a burst of window resize events
    Object.defineProperty(elem, "clientWidth", { value: 1200, configurable: true });
    Object.defineProperty(elem, "clientHeight", { value: 700, configurable: true });

    window.dispatchEvent(new Event("resize"));
    window.dispatchEvent(new Event("resize"));
    window.dispatchEvent(new Event("resize"));
    expect(fitSpy).not.toHaveBeenCalled();

    vi.advanceTimersByTime(65);
    expect(fitSpy).toHaveBeenCalledTimes(1);

    // Closing must remove the window listener so subsequent window resizes do nothing
    xterm.close();
    window.dispatchEvent(new Event("resize"));
    vi.advanceTimersByTime(100);
    expect(fitSpy).toHaveBeenCalledTimes(1);

    elem.remove();
  });
});

describe("WebTTY resize deduplication", () => {
  it("suppresses duplicate ResizeTerminal frames with identical dimensions", () => {
    const sent: string[] = [];
    let openCb: () => void = () => {};
    let resizeCb: (cols: number, rows: number) => void = () => {};

    const conn: Connection = {
      open: () => openCb(),
      close: vi.fn(),
      send: (s: string) => sent.push(s),
      isOpen: () => true,
      onOpen: (cb) => { openCb = cb; },
      onReceive: vi.fn(),
      onClose: vi.fn(),
    };

    const term: WebTTYTerminal = {
      info: () => ({ columns: 163, rows: 43 }),
      output: vi.fn(),
      showMessage: vi.fn(),
      removeMessage: vi.fn(),
      setWindowTitle: vi.fn(),
      setPreferences: vi.fn(),
      onInput: vi.fn(),
      onResize: (cb) => { resizeCb = cb; },
      reset: vi.fn(),
      deactivate: vi.fn(),
      close: vi.fn(),
    };

    const wt = new WebTTY(term, { create: () => conn }, "", "");
    const close = wt.open();

    const resizeMsgs = () => sent.filter((m) => m.startsWith(msgResizeTerminal));
    expect(resizeMsgs()).toEqual([`${msgResizeTerminal}{"columns":163,"rows":43}`]);

    // Identical resize reports are suppressed
    resizeCb?.(163, 43);
    resizeCb?.(163, 43);
    expect(resizeMsgs()).toHaveLength(1);

    // Changed dimensions are forwarded
    resizeCb?.(120, 40);
    expect(resizeMsgs()).toEqual([
      `${msgResizeTerminal}{"columns":163,"rows":43}`,
      `${msgResizeTerminal}{"columns":120,"rows":40}`,
    ]);

    close();
  });
});
