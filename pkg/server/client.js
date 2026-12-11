// GoX Micro-Runtime (~3 KB) — WebSocket bridge, buffered bind, @js exec/eval & DOM morphing
(() => {
  const root = document.getElementById("gox-root");
  if (!root) return;

  const isDev = root.getAttribute("data-gox-dev") === "1";
  const transitionMode = root.getAttribute("data-gox-transitions") || "none";
  const transitionsEnabled = transitionMode === "fade" || transitionMode === "slide";
  const proto = location.protocol === "https:" ? "wss:" : "ws:";
  let ws = null;
  let retryDelay = 150;
  let hasConnectedOnce = false;
  let activeTransition = null;
  let clientSeq = 0;
  let lastAck = 0;
  const debounceTimers = new Map();

  function clearAllDebounces() {
    for (const timer of debounceTimers.values()) {
      clearTimeout(timer);
    }
    debounceTimers.clear();
  }

  // Mirrors the WebSocket lifecycle on #gox-root as data-gox-state, so apps can show an
  // offline or reconnecting banner in pure CSS, and announces each change on window.
  function setState(state) {
    if (root.dataset.goxState === state) return;
    root.dataset.goxState = state;
    window.dispatchEvent(new CustomEvent("gox:connection", { detail: { state } }));
  }

  function connect() {
    const isReconnect = hasConnectedOnce;
    setState(isReconnect ? "reconnecting" : "connecting");
    const loc = encodeURIComponent(location.pathname + location.search);
    const wsPath = isReconnect && !isDev ? `/_gox/ws?path=${loc}&recover=1` : `/_gox/ws?path=${loc}`;
    ws = new WebSocket(`${proto}//${location.host}${wsPath}`);

    ws.onopen = () => {
      retryDelay = 150;
      if (isReconnect) {
        if (isDev) {
          // Dev server restarted (e.g. govex dev binary swap) — reload cleanly for fresh CSS + state
          location.reload();
          return;
        }
        // Production reconnect: preserve half-filled DOM inputs in memory without browser storage or page reload
        send({ type: "recover", binds: collectBinds(root) });
      }
      hasConnectedOnce = true;
      setState("connected");
    };

    ws.onmessage = async (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch {
        return;
      }

      if (msg.type === "patch") {
        if (typeof msg.ack === "number" && msg.ack > lastAck) {
          lastAck = msg.ack;
        }
        const applyPatch = () => {
          if (typeof msg.title === "string" && msg.title !== "" && document.title !== msg.title) {
            document.title = msg.title;
          }
          if (typeof msg.url === "string" && msg.url !== "") {
            const cur = location.pathname + location.search;
            if (msg.replace) {
              history.replaceState(null, "", msg.url);
            } else if (cur !== msg.url) {
              history.pushState(null, "", msg.url);
            }
          }
          if (typeof msg.css === "string") {
            let styleEl = document.getElementById("gox-dynamic-styles");
            if (!styleEl) {
              styleEl = document.createElement("style");
              styleEl.id = "gox-dynamic-styles";
              document.head.appendChild(styleEl);
            }
            if (styleEl.textContent !== msg.css) {
              styleEl.textContent = msg.css;
            }
          }
          const target = msg.target
            ? root.querySelector(`[data-gox-id="${CSS.escape(msg.target)}"]`) || root
            : root;
          morphRoot(target, msg.html);
        };

        const reduceMotion =
          typeof window.matchMedia === "function" &&
          window.matchMedia("(prefers-reduced-motion: reduce)").matches;

        if (msg.nav && transitionsEnabled && !reduceMotion) {
          if (typeof document.startViewTransition === "function") {
            if (activeTransition) {
              try {
                activeTransition.skipTransition();
              } catch {}
            }
            const vt = document.startViewTransition(applyPatch);
            activeTransition = vt;
            if (vt && vt.finished && typeof vt.finished.finally === "function") {
              vt.finished.finally(() => {
                if (activeTransition === vt) {
                  activeTransition = null;
                }
              });
            }
          } else {
            applyPatch();
            if (typeof root.animate === "function") {
              const frames =
                transitionMode === "slide"
                  ? [
                      { opacity: 0.72, transform: "translateX(12px)" },
                      { opacity: 1, transform: "translateX(0)" },
                    ]
                  : [{ opacity: 0.72 }, { opacity: 1 }];
              root.animate(frames, {
                duration: 180,
                easing: "cubic-bezier(0.22, 1, 0.36, 1)",
              });
            }
          }
        } else {
          applyPatch();
        }
      } else if (msg.type === "js_exec") {
        runJS(msg.code, msg.vars || {}, false);
      } else if (msg.type === "js_eval") {
        try {
          const val = await runJS(msg.code, msg.vars || {}, true);
          send({ type: "js_result", id: msg.id, value: val ?? null });
        } catch (err) {
          send({ type: "js_result", id: msg.id, error: String(err) });
        }
      }
    };

    ws.onclose = async () => {
      if (isDev) {
        // In `govex dev`, if the rebuild failed, reload immediately to show the Error Overlay
        try {
          const res = await fetch("/_gox/dev-status", { cache: "no-store" });
          if (res.ok) {
            const data = await res.json();
            if (data && data.ok === false && data.error) {
              location.reload();
              return;
            }
          }
        } catch {}
      }
      if (hasConnectedOnce) setState("reconnecting");
      // Equal jitter: wait between half and all of the backoff, so clients dropped by one
      // server restart do not all reconnect in the same instant. The 4000 ms cap still holds.
      setTimeout(connect, retryDelay / 2 + Math.random() * (retryDelay / 2));
      retryDelay = Math.min(retryDelay * 1.5, 4000);
    };
  }

  function send(payload) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      ws.send(JSON.stringify(payload));
    }
  }

  // Safely evaluates @js(...) by replacing $var references with __v["var"] lookups
  function runJS(code, vars, wantReturn) {
    const transformed = code.replace(
      /\$([a-zA-Z_][a-zA-Z0-9_]*(?:\.[a-zA-Z_][a-zA-Z0-9_]*)*(?:\(\))?)/g,
      (_, name) => `__v[${JSON.stringify(name)}]`
    );
    const body = wantReturn ? `return (${transformed});` : `${transformed};`;
    const fn = new Function("__v", body);
    return fn(vars);
  }

  function readControlValue(el) {
    return el.type === "checkbox" ? String(el.checked) : el.value;
  }

  // Collect all buffered [data-gox-bind] values and stamp sync tracking metadata
  function collectBinds(scope, seq) {
    const binds = {};
    scope.querySelectorAll("[data-gox-bind]").forEach((el) => {
      const key = el.getAttribute("data-gox-bind");
      if (!key) return;
      const val = readControlValue(el);
      binds[key] = val;
      el.__goxLastSent = val;
      if (seq > 0) {
        el.__goxSentSeq = seq;
      }
    });
    return binds;
  }

  function dispatchInputOrLiveBind(target) {
    if (!root.contains(target)) return;
    const seq = ++clientSeq;
    const val = readControlValue(target);
    target.__goxLastSent = val;
    target.__goxSentSeq = seq;

    if (target.hasAttribute("data-gox-on-input")) {
      const id = target.getAttribute("data-gox-on-input");
      send({ type: "event", id, value: val, seq, binds: collectBinds(root, seq) });
      return;
    }
    if (target.hasAttribute("data-gox-live")) {
      send({ type: "bind", seq, binds: collectBinds(root, seq) });
    }
  }

  // Delegated click handler (client-only @js, SPA links, and server events)
  root.addEventListener("click", (e) => {
    const jsTarget = e.target.closest("[data-gox-js-click]");
    if (jsTarget && root.contains(jsTarget)) {
      runJS(jsTarget.getAttribute("data-gox-js-click"), {}, false);
    }

    const link = e.target.closest("a[data-gox-link]");
    if (link && root.contains(link)) {
      if (!e.defaultPrevented && e.button === 0 && !e.metaKey && !e.ctrlKey && !e.shiftKey && !e.altKey) {
        e.preventDefault();
        const href = link.getAttribute("href") || "/";
        const replace = link.getAttribute("data-gox-replace") === "1";
        const cur = location.pathname + location.search;
        if (replace) {
          history.replaceState(null, "", href);
        } else if (cur !== href) {
          history.pushState(null, "", href);
        }
        send({ type: "navigate", path: href });
        return;
      }
    }

    const srvTarget = e.target.closest("[data-gox-on-click]");
    if (srvTarget && root.contains(srvTarget)) {
      const id = srvTarget.getAttribute("data-gox-on-click");
      const seq = ++clientSeq;
      send({ type: "event", id, seq, binds: collectBinds(root, seq) });
    }
  });

  window.addEventListener("popstate", () => {
    send({ type: "navigate", path: location.pathname + location.search });
  });

  // Delegated form submit handler
  root.addEventListener("submit", (e) => {
    const form = e.target.closest("[data-gox-on-submit]");
    if (!form || !root.contains(form)) return;
    e.preventDefault();
    clearAllDebounces();
    const id = form.getAttribute("data-gox-on-submit");
    const seq = ++clientSeq;
    send({ type: "event", id, seq, binds: collectBinds(root, seq) });
  });

  // Delegated input handler for client @js, onInput={...}, and debounced bind:live={...}
  root.addEventListener("input", (e) => {
    const jsTarget = e.target.closest("[data-gox-js-input]");
    if (jsTarget && root.contains(jsTarget)) {
      runJS(jsTarget.getAttribute("data-gox-js-input"), {}, false);
    }

    const target = e.target.closest("[data-gox-on-input], [data-gox-live]");
    if (!target || !root.contains(target)) return;

    const isDiscrete =
      target.tagName === "SELECT" ||
      (target.tagName === "INPUT" && (target.type === "checkbox" || target.type === "radio"));
    if (isDiscrete && !target.hasAttribute("data-gox-on-input")) {
      return;
    }

    const prevTimer = debounceTimers.get(target);
    if (prevTimer) {
      clearTimeout(prevTimer);
      debounceTimers.delete(target);
    }

    let delay = 150;
    if (isDiscrete) {
      delay = 0;
    } else if (target.hasAttribute("data-gox-live")) {
      const parsed = Number.parseInt(target.getAttribute("data-gox-live") || "150", 10);
      if (Number.isFinite(parsed) && parsed >= 0) {
        delay = parsed;
      }
    }

    if (delay === 0) {
      dispatchInputOrLiveBind(target);
      return;
    }
    const timer = setTimeout(() => {
      debounceTimers.delete(target);
      dispatchInputOrLiveBind(target);
    }, delay);
    debounceTimers.set(target, timer);
  });

  // Delegated change handler for client @js, onChange={...}, and immediate live sync on commit/select/checkbox
  root.addEventListener("change", (e) => {
    const jsTarget = e.target.closest("[data-gox-js-change]");
    if (jsTarget && root.contains(jsTarget)) {
      runJS(jsTarget.getAttribute("data-gox-js-change"), {}, false);
    }

    const target = e.target.closest("[data-gox-on-change], [data-gox-live]");
    if (!target || !root.contains(target)) return;

    const prevTimer = debounceTimers.get(target);
    if (prevTimer) {
      clearTimeout(prevTimer);
      debounceTimers.delete(target);
    }

    const val = readControlValue(target);
    if (target.hasAttribute("data-gox-on-change")) {
      const id = target.getAttribute("data-gox-on-change");
      const seq = ++clientSeq;
      target.__goxLastSent = val;
      target.__goxSentSeq = seq;
      send({ type: "event", id, value: val, seq, binds: collectBinds(root, seq) });
      return;
    }
    if (target.hasAttribute("data-gox-live") && target.__goxLastSent !== val) {
      const seq = ++clientSeq;
      target.__goxLastSent = val;
      target.__goxSentSeq = seq;
      send({ type: "bind", seq, binds: collectBinds(root, seq) });
    }
  });

  // Delegated keyboard and focus handlers for client @js and onKeyDown/onKeyUp/onFocus/onBlur.
  // Key events pass ev.key as the handler argument. focus/blur do not bubble, so the
  // delegated listeners use focusin/focusout and map them to the onFocus/onBlur attributes.
  function delegateEvent(domEvent, name, withKey) {
    const jsAttr = "data-gox-js-" + name;
    const srvAttr = "data-gox-on-" + name;
    root.addEventListener(domEvent, (e) => {
      if (!e.target || typeof e.target.closest !== "function") return;
      if (withKey && e.isComposing) return;

      const jsTarget = e.target.closest("[" + jsAttr + "]");
      if (jsTarget && root.contains(jsTarget)) {
        runJS(jsTarget.getAttribute(jsAttr), {}, false);
      }

      const target = e.target.closest("[" + srvAttr + "]");
      if (!target || !root.contains(target)) return;
      clearAllDebounces();
      const id = target.getAttribute(srvAttr);
      const seq = ++clientSeq;
      const payload = { type: "event", id, seq, binds: collectBinds(root, seq) };
      if (withKey) payload.value = e.key;
      send(payload);
    });
  }
  delegateEvent("keydown", "keydown", true);
  delegateEvent("keyup", "keyup", true);
  delegateEvent("focusin", "focus", false);
  delegateEvent("focusout", "blur", false);

  // Lightweight DOM morphing (preserves focus & unchanged nodes).
  // Patch nodes are parsed as <template> content, so SVG children are created
  // in the SVG namespace with case-correct attributes (viewBox,
  // preserveAspectRatio) — template parsing already does the createElementNS
  // work, and cloning those nodes preserves the namespace on insertion.
  function morphRoot(container, html) {
    const tpl = document.createElement("template");
    tpl.innerHTML = html.trim();
    morphChildren(container, tpl.content);
  }

  // The morphing key of a child element, or null for text nodes and unkeyed
  // elements (empty keys count as unkeyed).
  function childKey(node) {
    if (!node || node.nodeType !== Node.ELEMENT_NODE) return null;
    const key = node.getAttribute("data-gox-key");
    return key === null || key === "" ? null : key;
  }

  function morphChildren(fromParent, toParent) {
    const fromNodes = Array.from(fromParent.childNodes);
    const toNodes = Array.from(toParent.childNodes);

    // Keyed morphing: when incoming children carry data-gox-key, existing DOM
    // nodes are matched by key and moved with insertBefore instead of being
    // recreated positionally, so list inserts, removals and reorders keep DOM
    // identity — focus, selection and half-typed input state stay attached to
    // the right item. Non-keyed siblings keep positional matching among
    // themselves; duplicate keys fall back to plain positional morphing.
    if (toNodes.some((n) => childKey(n) !== null)) {
      const toKeys = new Set();
      let duplicated = false;
      for (const n of toNodes) {
        const k = childKey(n);
        if (k === null) continue;
        if (toKeys.has(k)) {
          duplicated = true;
          break;
        }
        toKeys.add(k);
      }
      if (!duplicated) {
        morphKeyedChildren(fromParent, fromNodes, toNodes);
        return;
      }
    }

    const max = Math.max(fromNodes.length, toNodes.length);

    for (let i = 0; i < max; i++) {
      const cur = fromNodes[i];
      const next = toNodes[i];

      if (!cur && next) {
        fromParent.appendChild(next.cloneNode(true));
      } else if (cur && !next) {
        fromParent.removeChild(cur);
      } else if (cur && next) {
        morphNode(cur, next);
      }
    }
  }

  // Reconciles keyed children: reuses live nodes, inserts fresh clones in
  // order, and removes the old children that are no longer wanted.
  function morphKeyedChildren(fromParent, fromNodes, toNodes) {
    const reusable = new Map();
    const unkeyed = [];
    for (const node of fromNodes) {
      const k = childKey(node);
      if (k === null) {
        unkeyed.push(node);
      } else if (!reusable.has(k)) {
        reusable.set(k, node);
      }
    }

    const placed = new Set();
    let cursor = null; // last child already sitting at its final position
    for (const next of toNodes) {
      const k = childKey(next);
      let live = null;
      if (k !== null) {
        live = reusable.get(k) || null;
      } else {
        while (unkeyed.length > 0) {
          const cand = unkeyed.shift();
          if (cand.parentNode === fromParent) {
            live = cand;
            break;
          }
        }
      }

      if (!live) {
        const fresh = next.cloneNode(true);
        fromParent.insertBefore(fresh, cursor ? cursor.nextSibling : fromParent.firstChild);
        cursor = fresh;
        continue;
      }

      placed.add(live);
      const after = morphNode(live, next);
      const anchor = cursor ? cursor.nextSibling : fromParent.firstChild;
      if (after !== anchor) {
        fromParent.insertBefore(after, anchor);
      }
      cursor = after;
    }

    for (const node of fromNodes) {
      if (!placed.has(node) && node.parentNode === fromParent) {
        fromParent.removeChild(node);
      }
    }
  }

  function morphNode(cur, next) {
    if (cur.nodeType !== next.nodeType || cur.nodeName !== next.nodeName) {
      return replaceNode(cur, next);
    }

    if (cur.nodeType === Node.TEXT_NODE) {
      if (cur.textContent !== next.textContent) {
        cur.textContent = next.textContent;
      }
      return cur;
    }

    if (cur.nodeType === Node.ELEMENT_NODE) {
      const isTextControl =
        cur.tagName === "TEXTAREA" ||
        (cur.tagName === "INPUT" && cur.type !== "checkbox" && cur.type !== "radio");

      let shouldSyncVal = true;
      let nextVal = "";
      if (isTextControl) {
        const prevServerVal =
          cur.__goxServerVal !== undefined
            ? cur.__goxServerVal
            : cur.tagName === "TEXTAREA"
              ? cur.hasAttribute("value")
                ? cur.getAttribute("value") ?? ""
                : cur.defaultValue
              : cur.getAttribute("value") ?? "";
        nextVal =
          cur.tagName === "TEXTAREA"
            ? next.hasAttribute("value")
              ? next.getAttribute("value") ?? ""
              : next.textContent
            : next.getAttribute("value") ?? "";

        const isFocused = document.activeElement === cur;
        const hasInFlight = (cur.__goxSentSeq || 0) > lastAck;
        const userHasUnsentEdits =
          cur.__goxLastSent === undefined
            ? cur.value !== prevServerVal
            : cur.value !== cur.__goxLastSent;
        const serverChangedValue =
          cur.__goxLastSent !== undefined
            ? nextVal !== cur.__goxLastSent
            : nextVal !== prevServerVal;

        shouldSyncVal = !isFocused || (!hasInFlight && !userHasUnsentEdits && serverChangedValue);
      }

      // Sync attributes (skip value overwrite on focused text inputs with newer local edits)
      for (const attr of Array.from(next.attributes)) {
        if (isTextControl && attr.name === "value" && !shouldSyncVal) {
          continue;
        }
        if (cur.getAttribute(attr.name) !== attr.value) {
          cur.setAttribute(attr.name, attr.value);
        }
      }
      for (const attr of Array.from(cur.attributes)) {
        if (isTextControl && attr.name === "value" && !shouldSyncVal) {
          continue;
        }
        if (!next.hasAttribute(attr.name)) {
          cur.removeAttribute(attr.name);
        }
      }

      if (isTextControl) {
        cur.__goxServerVal = nextVal;
        if (shouldSyncVal && cur.value !== nextVal) {
          cur.value = nextVal;
        }
        if (cur.tagName === "TEXTAREA") {
          return cur;
        }
      } else if (cur.tagName === "INPUT" && (cur.type === "checkbox" || cur.type === "radio")) {
        const hasInFlight = document.activeElement === cur && (cur.__goxSentSeq || 0) > lastAck;
        if (!hasInFlight) {
          cur.checked = next.hasAttribute("checked");
        }
      }

      morphChildren(cur, next);

      if (cur.tagName === "SELECT") {
        const hasInFlight = document.activeElement === cur && (cur.__goxSentSeq || 0) > lastAck;
        // Multiple selects manage per-option selectedness via their options;
        // forcing .value on them would drop the extra selections.
        if (!hasInFlight && !cur.multiple) {
          const selectVal = expectedSelectValue(next, cur);
          if (selectVal !== null && cur.value !== selectVal) {
            cur.value = selectVal;
          }
        }
      }
      return cur;
    }
    return cur;
  }

  // The expected <select> value: the explicit value attribute first, otherwise
  // the <option selected> element for bound selects whose selection is rendered
  // on the options instead of the select itself. Unbound selects return null so
  // a user-chosen value survives patches after interaction.
  function expectedSelectValue(next, cur) {
    const attrVal = next.getAttribute("value");
    if (attrVal !== null) {
      return attrVal;
    }
    const isBound =
      cur.hasAttribute("data-gox-bind") ||
      cur.hasAttribute("data-gox-live") ||
      cur.hasAttribute("data-gox-on-change") ||
      cur.hasAttribute("data-gox-on-input");
    if (!isBound) {
      return null;
    }
    const opt = next.querySelector("option[selected]");
    if (opt) {
      return optionValue(opt);
    }
    const first = next.querySelector("option");
    return first ? optionValue(first) : "";
  }

  function optionValue(opt) {
    const v = opt.getAttribute("value");
    return v !== null ? v : (opt.textContent || "").trim();
  }

  // Replaces `cur` with a clone of `next` without ever dropping the node
  // holding focus out of the document: the clone is inserted before the old
  // node first and the old node is removed after, so a focused control is not
  // blurred mid-morph.
  function replaceNode(cur, next) {
    const parent = cur.parentNode;
    const fresh = next.cloneNode(true);
    if (!parent) {
      return fresh;
    }
    const wasActive = document.activeElement === cur;
    const hadSelection =
      wasActive &&
      typeof cur.selectionStart === "number" &&
      typeof cur.selectionEnd === "number";
    const selStart = hadSelection ? cur.selectionStart : null;
    const selEnd = hadSelection ? cur.selectionEnd : null;
    parent.insertBefore(fresh, cur);
    parent.removeChild(cur);
    restoreFocus(fresh, wasActive, selStart, selEnd);
    return fresh;
  }

  // If the replaced node was the active element, focus the replacement and put
  // the caret/selection back where the user had it.
  function restoreFocus(el, wasActive, selStart, selEnd) {
    if (!wasActive) return;
    try {
      el.focus();
    } catch {
      // non-focusable replacement: nothing sensible to restore
    }
    if (selStart === null || selEnd === null) return;
    const isTextControl =
      el.tagName === "TEXTAREA" ||
      (el.tagName === "INPUT" && el.type !== "checkbox" && el.type !== "radio");
    if (isTextControl && typeof el.setSelectionRange === "function") {
      try {
        el.setSelectionRange(selStart, selEnd);
      } catch {
        // read-only or detached control: leave the caret at the default spot
      }
    }
  }

  connect();
})();
