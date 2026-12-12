import { useEffect, useRef, useState } from "react";
import { api, type Operator } from "./api";
import { CaseScreen } from "./CaseScreen";
import { Cases } from "./Cases";
import { createChord, ignoreKey } from "./keys";
import { Login } from "./Login";
import { ErrorLine, Safe } from "./ui";
import { parseRoute, parseToken, replaceTo, type Route } from "./route";
import { signOut as endSession } from "./session";
import {
  describeState,
  fetchStatus,
  formatTime,
  guardOverlap,
  type StateView,
  type StatusResponse,
} from "./status";

const POLL_MS = 5000;

const GLYPH = {
  Ready: "●",
  Starting: "◐",
  "Cannot reach the server": "▲",
} as const;

const CLASS = {
  Ready: "ready",
  Starting: "starting",
  "Cannot reach the server": "down",
} as const;

function currentRoute(): Route {
  return parseRoute(window.location.pathname, window.location.hash);
}

export function App() {
  const [view, setView] = useState<StateView | null>(null);
  const [last, setLast] = useState<StatusResponse | null>(null);
  const [route, setRoute] = useState<Route>(currentRoute);
  // undefined: still checking. null: not signed in.
  const [operator, setOperator] = useState<Operator | null | undefined>(undefined);
  const [logoutError, setLogoutError] = useState<string | null>(null);
  const chord = useRef(createChord());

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
      .then((s) => setOperator(s.operator))
      .catch(() => setOperator(null));
    return () => {
      window.removeEventListener("hashchange", onRoute);
      window.removeEventListener("popstate", onRoute);
      window.removeEventListener("fartex:unauthorized", onUnauth);
    };
  }, []);

  // Signed out: go to sign-in. Signed in with no token: leave sign-in.
  useEffect(() => {
    if (operator === undefined) return;
    if (operator === null && route.name !== "login") {
      replaceTo(window.location.pathname, "#/login");
    } else if (operator && route.name === "login" && !parseToken(window.location.hash)) {
      replaceTo("/", "#/");
    }
  }, [operator, route]);

  // g then c: back to the case list, from any screen.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement | null;
      if (ignoreKey(e, { tag: t?.tagName ?? "", editable: !!t?.isContentEditable })) return;
      if (chord.current.press(e.key, Date.now()) === "cases") {
        window.location.hash = "#/";
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, []);

  const signedIn = () => {
    api
      .getSession()
      .then((s) => setOperator(s.operator))
      .catch(() => setOperator(null));
  };
  // Sign out only when the server says the session ended. A failed request
  // leaves the person signed in, and the page says so.
  const signOut = () => {
    void endSession(() => api.logout()).then((result) => {
      if (result.signedOut) {
        setLogoutError(null);
        setOperator(null);
        replaceTo("/", "#/login");
      } else {
        setLogoutError(result.message);
      }
    });
  };

  const unreachable = view?.label === "Cannot reach the server";
  const model = last ? last.model : "unknown";

  let body;
  if (route.name === "login") {
    body = <Login onSignedIn={signedIn} />;
  } else if (operator === undefined) {
    body = (
      <main>
        <p role="status">Checking your sign-in...</p>
      </main>
    );
  } else if (operator === null) {
    body = (
      <main>
        <p role="status">Going to sign-in...</p>
      </main>
    );
  } else if (route.name === "cases") {
    body = <Cases />;
  } else if (route.name === "case") {
    body = <CaseScreen key={route.id} caseId={route.id} />;
  } else {
    body = (
      <main>
        <h1>Page not found</h1>
        <p>
          <a href="#/">Go to the case list</a>
        </p>
      </main>
    );
  }

  return (
    <>
      <header className="bar">
        <a className="name" href="#/">
          fartex
        </a>
        <span className="version">
          {last
            ? `version ${last.version}${unreachable ? " (last known)" : ""}`
            : "version unknown"}
        </span>
        <span
          className={`state ${view ? CLASS[view.label] : "starting"}`}
          role="status"
          aria-live="polite"
        >
          <span aria-hidden="true">{view ? GLYPH[view.label] : GLYPH.Starting}</span>{" "}
          {view ? view.label : "Starting"}
        </span>
        {operator && (
          <span className="who">
            Signed in as <Safe text={operator.name} />{" "}
            <button type="button" onClick={signOut}>
              Sign out
            </button>
          </span>
        )}
      </header>
      {logoutError && operator && <ErrorLine message={logoutError} />}
      {unreachable && (
        <p className="notice banner">
          {view?.lastGoodAt
            ? `The last good answer came at ${formatTime(view.lastGoodAt)}. What is shown below may be out of date.`
            : "No answer from the server yet."}
        </p>
      )}
      {body}
      <footer className="foot">
        AI model: {model}
        {unreachable && last ? " (last known)" : ""}
      </footer>
    </>
  );
}
