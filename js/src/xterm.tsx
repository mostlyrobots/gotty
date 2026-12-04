import { IDisposable, Terminal } from "@xterm/xterm";
import { Unicode11Addon } from '@xterm/addon-unicode11';
import { FitAddon } from '@xterm/addon-fit';
import { WebLinksAddon } from '@xterm/addon-web-links';
import { WebglAddon } from '@xterm/addon-webgl';
import { ImageAddon } from '@xterm/addon-image';
import { DownloadEvent, Osc7777Receiver, triggerBrowserDownload } from "./osc7777";

export class GoTTYXterm {
    // The HTMLElement that contains our terminal
    elem: HTMLElement;

    // The xtermjs.XTerm
    term: Terminal;

    resizeListener: () => void;
    windowResizeHandler: () => void;
    windowResizeTimer?: ReturnType<typeof setTimeout>;

    message: HTMLElement;
    messageTimeout: number;
    messageTimer!: NodeJS.Timeout;

    onResizeHandler!: IDisposable;
    onDataHandler!: IDisposable;

    fitAddOn: FitAddon;
    toServer!: (data: string | Uint8Array) => void;
    encoder: TextEncoder;
    altIsMeta: boolean = false;
    // Rewrites typed input before it is sent; set by the mobile key strip so
    // its armed modifiers apply to the phone keyboard's next character.
    inputTransformer: ((data: string) => string) | null = null;
    onOsc7777?: (dl: DownloadEvent) => void;
    osc7777Receiver: Osc7777Receiver;

    constructor(elem: HTMLElement, preferences: Record<string, unknown> = {}) {
        this.elem = elem;
        this.encoder = new TextEncoder();
        this.term = new Terminal({
            allowProposedApi: true,
            customGlyphs: true,
            rescaleOverlappingGlyphs: true,
        });

        const unicode11Addon = new Unicode11Addon();
        this.term.loadAddon(unicode11Addon);
        this.term.unicode.activeVersion = '11';

        this.setPreferences(preferences);

        this.fitAddOn = new FitAddon();
        this.term.loadAddon(new WebLinksAddon());
        this.term.loadAddon(this.fitAddOn);
        this.term.loadAddon(new ImageAddon());

        this.message = elem.ownerDocument.createElement("div");
        this.message.className = "xterm-overlay";
        this.messageTimeout = 2000;

        this.resizeListener = () => {
            if (this.elem.clientWidth === 0 || this.elem.clientHeight === 0) {
                return;
            }
            this.fitAddOn.fit();
            this.term.scrollToBottom();
            this.showMessage(String(this.term.cols) + "x" + String(this.term.rows), this.messageTimeout);
        };

        this.windowResizeHandler = () => {
            if (this.windowResizeTimer !== undefined) {
                clearTimeout(this.windowResizeTimer);
            }
            this.windowResizeTimer = setTimeout(() => {
                this.windowResizeTimer = undefined;
                this.resizeListener();
            }, 60);
        };

        this.term.open(elem);
        // xterm already turns off autocorrect, autocapitalize and spellcheck
        // on its input; also turn off autocomplete, so phone keyboards don't
        // suggest or rewrite shell commands.
        this.term.textarea?.setAttribute("autocomplete", "off");

        try {
            this.term.loadAddon(new WebglAddon());
        } catch (e) {
            console.warn("WebGL renderer failed to load, using canvas fallback", e);
        }

        if (elem.ownerDocument.defaultView?.getComputedStyle(elem).visibility !== "hidden") {
            this.term.focus();
        }
        this.resizeListener();

        // Pre-register the alt_is_meta handler; it's a no-op unless altIsMeta is true.
        this.setupAltIsMeta();

        this.setupOsc52();
        this.osc7777Receiver = new Osc7777Receiver((dl) => {
            triggerBrowserDownload(dl.filename, dl.data);
            if (this.onOsc7777) {
                this.onOsc7777(dl);
            }
        });
        this.setupOsc7777();

        window.addEventListener("resize", this.windowResizeHandler);
    };

    info(): { columns: number, rows: number } {
        return { columns: this.term.cols, rows: this.term.rows };
    };

    // Re-fit to the container. Needed after a font change: the cell size
    // changes but the grid keeps its cols/rows, so the terminal would
    // otherwise overflow the window rather than reflow.
    refit(): void {
        this.resizeListener();
    };

    // Fit to the container without scrolling to the bottom or showing the
    // size overlay. Used when the on-screen keyboard opens or closes, so a
    // user reading the scrollback keeps their place.
    fit(): void {
        if (this.elem.clientWidth === 0 || this.elem.clientHeight === 0) {
            return;
        }
        this.fitAddOn.fit();
    };

    // This gets called from the Websocket's onReceive handler
    output(data: Uint8Array) {
        this.term.write(data);
    };

    getMessage(): HTMLElement {
        return this.message;
    }

    showMessage(message: string, timeout: number) {
        this.message.textContent = message;
        this.showMessageElem(timeout);
    }

    showMessageElem(timeout: number) {
        this.elem.appendChild(this.message);

        if (this.messageTimer) {
            clearTimeout(this.messageTimer);
        }
        if (timeout > 0) {
            this.messageTimer = setTimeout(() => {
                try {
                    this.elem.removeChild(this.message);
                } catch (error) {
                    console.error(error);
                }
            }, timeout);
        }
    };

    removeMessage(): void {
        if (this.message.parentNode == this.elem) {
            this.elem.removeChild(this.message);
        }
    }

    setWindowTitle(title: string) {
        if (title && !title.includes("@") && !title.startsWith("/bin/")) {
            document.title = title;
        }
    };

    setPreferences(value?: Record<string, unknown> | null) {
        if (!value) {
            return;
        }

        // Apply font settings first so the renderer initializes with the
        // correct font metrics before any renderer-specific logic.
        const keys = Object.keys(value);
        const fontKeys = keys.filter(k => k === "font-family" || k === "font-size");
        const otherKeys = keys.filter(k => k !== "font-family" && k !== "font-size");

        for (const key of [...fontKeys, ...otherKeys]) {
            switch (key) {
                case "font-family":
                    this.term.options.fontFamily = value[key] as string;
                    break;
                case "font-size":
                    this.term.options.fontSize = value[key] as number;
                    break;
                case "EnableWebGL":
                    // Already loaded by default in constructor — skip to avoid
                    // orphaning the first WebglAddon with a duplicate.
                    break;
                case "cursor-blink":
                    this.term.options.cursorBlink = value[key] as boolean;
                    break;
                case "cursor-style":
                    this.term.options.cursorStyle = value[key] as "block" | "underline" | "bar";
                    break;
                case "scrollback-lines":
                    this.term.options.scrollback = value[key] as number;
                    break;
                case "theme":
                    this.term.options.theme = value[key] as object;
                    break;
                case "alt-is-meta":
                    this.altIsMeta = value[key] as boolean;
                    break;
            }
        }
    };

    setupAltIsMeta() {
        this.term.attachCustomKeyEventHandler((event: KeyboardEvent) => {
            if (!this.altIsMeta) return true;

            // Only handle Alt+key without Ctrl/Meta
            if (!event.altKey || event.ctrlKey || event.metaKey) return true;

            // Skip special keys that should be handled by the browser
            // (Tab, arrows, function keys, etc.)
            if (event.code.startsWith('Alt') || event.code === 'Tab') return true;

            // Determine the character to send with the Escape prefix
            let char: string | null = null;

            if (event.code.startsWith('Key') && event.code.length === 4) {
                // Letter keys: use event.code to get the base character,
                // which works correctly on macOS where Option composes characters
                const letter = event.code[3];
                char = event.shiftKey ? letter : letter.toLowerCase();
            } else if (event.code.startsWith('Digit') && event.code.length === 6) {
                // Digit keys: handle unshifted digits and shifted symbols
                const digit = event.code[5];
                if (!event.shiftKey) {
                    char = digit;
                } else {
                    // Shifted digit keys produce symbols; use event.key
                    if (event.key.length === 1) {
                        char = event.key;
                    }
                }
            } else if (event.key === ' ') {
                // Alt+Space -> M-SPC
                char = ' ';
            } else if (event.key.length === 1 && event.key !== ' ') {
                // Other single-character keys (., /, ;, ', [, ], etc.)
                char = event.key;
            }

            if (char !== null) {
                event.preventDefault();
                this.toServer(this.encoder.encode('\x1b' + char));
                return false;
            }

            return true;
        });
    };

    setupOsc52() {
        const fallbackCopy = (text: string) => {
            const sel = document.getSelection();
            const ranges: Range[] = [];
            if (sel) for (let i = 0; i < sel.rangeCount; i++) ranges.push(sel.getRangeAt(i));
            const ta = document.createElement("textarea");
            ta.value = text;
            ta.setAttribute("readonly", "");
            ta.style.position = "fixed";
            ta.style.top = "-9999px";
            ta.style.left = "-9999px";
            document.body.appendChild(ta);
            ta.select();
            try { document.execCommand("copy"); } catch {}
            document.body.removeChild(ta);
            if (sel) {
                sel.removeAllRanges();
                for (const r of ranges) sel.addRange(r);
            }
            this.term.focus();
        };
        this.term.parser.registerOscHandler(52, (data: string) => {
            const semi = data.indexOf(";");
            const b64 = semi >= 0 ? data.slice(semi + 1) : data;
            if (b64.length === 0 || b64.length > 2 * 1024 * 1024) return true;
            if (b64.charAt(b64.length - 1) === "?") return true;
            try {
                const bin = atob(b64);
                const bytes = new Uint8Array(bin.length);
                for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
                const text = new TextDecoder().decode(bytes);
                if (navigator.clipboard && navigator.clipboard.writeText) {
                    navigator.clipboard.writeText(text).catch(() => fallbackCopy(text));
                } else {
                    fallbackCopy(text);
                }
            } catch {}
            return true;
        });
    };

    setupOsc7777() {
        this.term.parser.registerOscHandler(7777, (data: string) => {
            return this.osc7777Receiver.handle(data);
        });
    };

    sendInput(data: Uint8Array) {
        return this.toServer(data)
    }

    onInput(callback: (input: string | Uint8Array) => void) {
        this.encoder = new TextEncoder()
        this.toServer = callback;

        // I *think* we're ok like this, but if not, we can dispose
        // of the previous handler and put the new one in place.
        if (this.onDataHandler !== undefined) {
            return
        }

        this.onDataHandler = this.term.onData((input) => {
            const out = this.inputTransformer ? this.inputTransformer(input) : input;
            if (out !== "") {
                this.toServer(this.encoder.encode(out));
            }
        });
    };

    setInputTransformer(fn: ((data: string) => string) | null): void {
        this.inputTransformer = fn;
    };

    onResize(callback: (colmuns: number, rows: number) => void) {
        this.onResizeHandler?.dispose();
        this.onResizeHandler = this.term.onResize(() => {
            callback(this.term.cols, this.term.rows);
        });
    };

    deactivate(): void {
        this.onDataHandler?.dispose();
        this.onResizeHandler?.dispose();
        this.term.blur();
    }

    reset(): void {
        this.removeMessage();
        this.term.clear();
    }

    close(): void {
        if (this.windowResizeTimer !== undefined) {
            clearTimeout(this.windowResizeTimer);
            this.windowResizeTimer = undefined;
        }
        if (this.messageTimer) {
            clearTimeout(this.messageTimer);
        }
        window.removeEventListener("resize", this.windowResizeHandler);
        this.term.dispose();
    }

    disableStdin(): void {
        this.term.options.disableStdin = true;
    }

    enableStdin(): void {
        this.term.options.disableStdin = false;
    }

    focus(): void {
        this.term.focus();
    }
}