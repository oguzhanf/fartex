import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

const qualification = JSON.parse(readFileSync(new URL("./qualification.json", import.meta.url)));
const requiredDecisions = [
  "renderer", "candidateAndRunnerPins", "benchmarkEnvironment", "frameTimePolicy", "memoryPolicy",
  "labelCostPolicy", "density", "identifierAuthorities", "reviewerRole", "identityResolution",
  "replayModes", "replayLimits", "handoffMarker", "attentionClassification", "interruptionChannel",
  "pathSteps", "statusFacts", "unknowns", "graphInteractions", "screenshotMatrix", "shortcuts",
  "frequentActions", "laptopProfile", "wallProfile", "screenReaderBrowser", "screenshotReview",
];
const gates = {
  initialBytes: 190000, graphBytes: 260000, localMs: 100, queryMs: 1000, findingMs: 2000,
  warmCaseMs: 1000, graphAttemptMs: 120000, frequentActionSteps: 2, wholeCaseKeys: 1,
  movedNodes: 0, unlabeledVisibleLinesWhenOn: 0, visibleCaptionsWhenOff: 0, upstreamConsoleVisits: 0,
  contrast: "WCAG 2.2 AA",
};
const pins = {
  sigma3: "3.0.3", sigma4: "4.0.6", cytoscape: "3.35.1", graphology: "0.26.0",
  graphologyTypes: "0.24.8", playwrightCore: "1.66.0", chromium: "156.0.8078.149-1~deb12u1",
  nodeImage: "node:22.16.0-bookworm-slim@sha256:048ed02c5fd52e86fda6fbd2f6a76cf0d4492fd6c6fee9e2c463ed5108da0e34",
};
const hash = value => typeof value === "string" && /^[a-f0-9]{64}$/.test(value);
const text = value => typeof value === "string" && !!value.trim();

function validate(q) {
  assert.deepEqual(q.pins, pins);
  assert.deepEqual(q.gates, gates);
  assert.equal(q.fixtureSha256, "6b3190b627d7c45fe06ca62ea205b82336318483b2802f3ed148651a1289a818");
  assert.equal(q.migrationHead, "0038_brief_review_fixes.sql");
  assert.deepEqual(q.case, {initial:500, updates:18, nodesPerUpdate:250, final:5000, edges:6699});
  assert.deepEqual(q.accessibility, {
    themes:["dark","light"], displays:["13-inch","wall"], surfaces:["graph","table","outline"],
    checks:["contrast","zoom","focus order","focus restoration","keyboard","screen reader","state words"],
  });
  for (const lane of ["synthetic","recorded","live"]) {
    const entry = q.lanes[lane];
    assert.equal(entry?.source, lane, "missing lane or wrong source for " + lane);
    if (entry.receipt !== null) {
      assert.equal(entry.receipt.source, lane);
      assert.equal(entry.receipt.replay, lane === "recorded");
      assert.ok(hash(entry.receipt.sha256));
      if (lane === "live") assert.ok(hash(entry.receipt.s1Approval) && hash(entry.receipt.isolation));
    }
  }
  const pending = requiredDecisions.filter(k => !text(q.ownerChoices?.[k]));
  if (q.status !== "approved") pending.push("approval");
  if (!["sigma3","sigma4","cytoscape"].includes(q.ownerChoices?.renderer)) pending.push("measured renderer");
  for (const key of ["builds", "environment", "samples", "summary", "parity", "screenshots", "trace"]) {
    if (!hash(q.evidence?.[key])) pending.push(key + " SHA-256");
  }
  if (!text(q.protectedRubricRef)) pending.push("protected rubric reference");
  if (!q.lanes.synthetic.receipt) pending.push("synthetic receipt");
  if (!hash(q.browser?.imageSha256)) pending.push("browser image");
  for (const key of ["cpu", "graphics", "architecture"]) if (!text(q.browser?.[key])) pending.push(key);
  for (const key of ["cores", "memoryBytes"]) if (!(q.browser?.[key] > 0)) pending.push(key);
  assert.deepEqual(q.browser?.viewport, [1280,800]);
  assert.equal(q.browser.dpr, 1);
  assert.ok(!pending.length, "Qualification open. Missing " + pending.join(", "));
}

test("requires measurement and approved gates", () => validate(qualification));
