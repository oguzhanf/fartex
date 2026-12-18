import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, type Operator } from "./api";
import { isModalOpen, runCommand } from "./commands";
import { clampPanel, loadPrefs, savePrefs, type LayoutPrefs } from "./layoutPrefs";
import { createKeymap } from "./keymap";
import { Login } from "./Login";
import { MODEL_POLL_MS, readModel } from "./modelStatus";
import type { PaletteItem } from "./palette";
import { allowDemo, parseRoute, parseToken, replaceTo, sectionHref, type Route } from "./route";
import { signOut as endSession } from "./session";
import { AppFrame } from "./shell/AppFrame";
import { LayoutContext, type LayoutValue } from "./shell/layout";
import { notify, shell, useShell } from "./shellStore";
import { describeState, fetchStatus, guardOverlap, type StateView, type StatusResponse } from "./status";
import { ErrorLine, NowContext, useTick } from "./ui";

const CaseWorkspace = lazy(() => import("./workspace/CaseWorkspace"));
const Cases = lazy(() => import("./Cases").then(m => ({ default: m.Cases })));
const Attention = lazy(() => import("./shell/NeedsAttention"));
const Palette = lazy(() => import("./shell/Palette"));
const KeyHelp = lazy(() => import("./shell/KeyHelp"));
/** The graph demo is in `vite dev` and in a build made with VITE_DEMO=1. A production build has neither the route nor the code. */
const DEMO = import.meta.env.DEV || import.meta.env.VITE_DEMO === "1";
const DevGraph = DEMO ? lazy(() => import("./DevGraph")) : null;

const POLL_MS = 5000;
/** Relative times ("3 min ago") move once in a while. The strip has its own one-second clock. */
const CLOCK_MS = 15000;

function currentRoute(): Route {
  return allowDemo(parseRoute(window.location.pathname, window.location.hash), DEMO);
}

const pageTitle = (route: Route): string => (route.name === "cases" ? "Cases" : route.name === "case" ? "Case" : "fartex");

export function App() {
  const [view, setView] = useState<StateView | null>(null);
  const [last, setLast] = useState<StatusResponse | null>(null);
  const [route, setRoute] = useState<Route>(currentRoute);
  // undefined: still checking. null: not signed in.
  const [operator, setOperator] = useState<Operator | null | undefined>(undefined);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const [prefs, setPrefs] = useState<LayoutPrefs>(() => loadPrefs());
  const keymap = useRef(createKeymap());
  const now = useTick(CLOCK_MS);
  const s = useShell();

  const layout = useMemo<LayoutValue>(
    () => ({
      prefs,
      update: (patch) =>
        setPrefs((p) => {
          const next = { ...p, ...patch };
          savePrefs(next);
          return next;
        }),
    }),
    [prefs],
  );

  useEffect(() => {
    let stop = false;
    let lastGood: Date | null = null;
    const ctl = new AbortController();
    const tick = guardOverlap(async () => {
      const r = await fetchStatus(ctl.signal);
      if (stop) return;
      const v = describeState(r, lastGood);
      lastGood = v.lastGoodAt;
      setView(v);
      if (r.ok) setLast(r.status);
    });
    void tick();
    const id = setInterval(tick, POLL_MS);
    return () => {
      stop = true;
      ctl.abort();
      clearInterval(id);
    };
  }, []);

  // The AI model: read from its own route, once signed in, and again now and then.
  const signedInNow = !!operator;
  useEffect(() => {
    if (!signedInNow) return;
    let stop = false;
    const tick = async () => {
      const m = await readModel(() => api.getModel());
      if (!stop) shell.setModel(m);
    };
    void tick();
    const id = setInterval(tick, MODEL_POLL_MS);
    return () => {
      stop = true;
      clearInterval(id);
    };
  }, [signedInNow]);

  // Route and session.
  useEffect(() => {
    const onRoute = () => setRoute(currentRoute());
    const onUnauth = () => {
      setOperator(null);
      if (currentRoute().name !== "login") window.location.hash = "#/login";
    };
    window.addEventListener("hashchange", onRoute);
    window.addEventListener("popstate", onRoute);
    window.addEventListener("fartex:unauthorized", onUnauth);
    api
      .getSession()
      .then((x) => setOperator(x.operator))
      .catch(() => setOperator(null));
    return () => {
      window.removeEventListener("hashchange", onRoute);
      window.removeEventListener("popstate", onRoute);
      window.removeEventListener("fartex:unauthorized", onUnauth);
    };
  }, []);

  // Signed out: go to sign-in. Signed in with no token: leave sign-in. The demo route needs no session.
  useEffect(() => {
    if (operator === undefined || route.name === "dev-graph") return;
    if (operator === null && route.name !== "login") {
      replaceTo(window.location.pathname, "#/login");
    } else if (operator && route.name === "login" && !parseToken(window.location.hash)) {
      replaceTo("/", "#/");
    }
  }, [operator, route]);

  // The case that "go to" keys refer to: the open one.
  const caseId = route.name === "case" ? route.id : (s.caseInfo?.id ?? null);

  const newCase = useCallback(() => {
    if (runCommand("newCase")) return;
    shell.setPending("newCase");
    window.location.hash = "#/";
  }, []);

  // Global keys. The keymap keeps the state of the two-key commands.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented) return;
      const t = e.target as HTMLElement | null;
      const cmd = keymap.current.handle({
        key: e.key,
        ctrlKey: e.ctrlKey,
        metaKey: e.metaKey,
        altKey: e.altKey,
        shiftKey: e.shiftKey,
        target: { tag: t?.tagName ?? "", editable: !!t?.isContentEditable },
        now: Date.now(),
      });
      if (!cmd || route.name === "login") return;
      const st = shell.get();
      if (cmd.type === "palette") {
        e.preventDefault();
        if (st.paletteOpen) shell.closePalette();
        else if (!isModalOpen()) shell.openPalette();
        return;
      }
      if (isModalOpen()) return;
      switch (cmd.type) {
        case "rail":
          e.preventDefault();
          layout.update({ railCollapsed: !prefs.railCollapsed });
          break;
        case "panel":
          e.preventDefault();
          layout.update({ panelCollapsed: !prefs.panelCollapsed });
          break;
        case "help":
          e.preventDefault();
          shell.openHelp();
          break;
        case "newCase":
          if (route.name === "case" || route.name === "cases") {
            e.preventDefault();
            newCase();
          }
          break;
        case "goto":
          e.preventDefault();
          if (cmd.target === "cases") window.location.hash = "#/";
          else if (caseId) window.location.hash = sectionHref(caseId, cmd.target);
          else notify("Open a case first.");
          break;
        case "collect":
        case "upload":
        case "investigate":
        case "guidedCollection":
          if (!runCommand(cmd.type)) notify("Open a case first.");
          break;
        default:
          runCommand(cmd.type);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [route, caseId, prefs.railCollapsed, prefs.panelCollapsed, layout, newCase]);

  // Keep the lower panel inside the window when the window gets smaller.
  useEffect(() => {
    const onResize = () => {
      if (prefs.panelHeight === null) return; // the default follows the window by itself
      const h = clampPanel(prefs.panelHeight, window.innerHeight - 70);
      if (h !== prefs.panelHeight) layout.update({ panelHeight: h });
    };
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, [prefs.panelHeight, layout]);

  const signedIn = () => {
    api
      .getSession()
      .then((x) => setOperator(x.operator))
      .catch(() => setOperator(null));
  };
  // Sign out only when the server says the session ended. A failed request
  // leaves the person signed in, and the page says so.
  const signOut = useCallback(() => {
    void endSession(() => api.logout()).then((result) => {
      if (result.signedOut) {
        setLogoutError(null);
        setOperator(null);
        replaceTo("/", "#/login");
      } else {
        setLogoutError(result.message);
      }
    });
  }, []);

  // Items that every screen offers in the palette.
  useEffect(() => {
    const items: PaletteItem[] = [
      { id: "go-cases", group: "Go to", title: "Case list", hint: "g c", keywords: ["cases"], run: () => (window.location.hash = "#/") },
      { id: "act-new", group: "Actions", title: "New case", hint: "n", run: newCase },
      { id: "act-help", group: "Actions", title: "Show the list of keys", hint: "?", keywords: ["help", "shortcuts"], run: shell.openHelp },
      { id: "act-signout", group: "Actions", title: "Sign out", keywords: ["log out"], run: signOut },
    ];
    shell.setPaletteItems("app", operator ? items : null);
  }, [newCase, signOut, operator]);

  let body;
  if (route.name === "dev-graph" && DevGraph) {
    body = (
      <Suspense fallback={<p role="status">Loading the graph...</p>}>
        <DevGraph n={route.n} open={/[?&]open(=1)?(&|$)/.test(window.location.hash)} />
      </Suspense>
    );
  } else if (route.name === "login") {
    body = <Login onSignedIn={signedIn} />;
  } else if (operator === undefined) {
    body = (
      <main className="login">
        <p role="status">Checking your sign-in...</p>
      </main>
    );
  } else if (operator === null) {
    body = (
      <main className="login">
        <p role="status">Going to sign-in...</p>
      </main>
    );
  } else {
    let inner;
    if (route.name === "cases") inner = <Suspense fallback={<p role="status">Loading cases…</p>}><Cases /></Suspense>;
    else if (route.name === "case") {
      inner = (
        <Suspense fallback={<p className="ws-message" role="status">Loading the case...</p>}>
          <CaseWorkspace key={`${operator.id}:${route.id}`} caseId={route.id} section={route.section} briefPage={route.briefPage} operatorId={operator.id} investigator={operator.investigator} />
        </Suspense>
      );
    } else {
      inner = (
        <div className="ws-message">
          <h1>Page not found</h1>
          <a href="#/" className="btn">
            Go to the case list
          </a>
        </div>
      );
    }
    body = (
      <AppFrame route={route} heading={pageTitle(route)} operator={operator} view={view} last={last} onSignOut={signOut}
        attention={(route.name === "cases" || route.name === "case") &&
          <Suspense fallback={null}><Attention key={operator.id} operatorId={operator.id} caseId={route.name === "case" ? route.id : null} /></Suspense>}>
        {logoutError && <ErrorLine message={logoutError} />}
        {inner}
      </AppFrame>
    );
  }

  const signedInShell = route.name !== "login" && route.name !== "dev-graph" && operator;
  return (
    <NowContext.Provider value={now}>
      <LayoutContext.Provider value={layout}>
        {body}
        {signedInShell && (
          <Suspense fallback={null}>
            {s.paletteOpen && <Palette />}
            {s.helpOpen && <KeyHelp />}
          </Suspense>
        )}
      </LayoutContext.Provider>
    </NowContext.Provider>
  );
}
