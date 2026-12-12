import { describe, expect, it } from "vitest";
import { headerForm } from "./header";

describe("headerForm: a column header is cut by rule, never in the middle of a word", () => {
  it("shows the word and the count when they fit", () => {
    expect(headerForm("Endpoints", 12, 190)).toBe("full");
    expect(headerForm("Collections", 3, 168)).toBe("full");
    expect(headerForm("Addresses", 120, 168)).toBe("full");
  });
  it("shows the longest kind name with its count and total in a compact column: 'ADDRESSES 8 OF 160' in one slot of 137 px", () => {
    expect(headerForm("Addresses", 8, 137, 160)).toBe("full");
    expect(headerForm("Processes", 24, 137, 250)).toBe("full");
    expect(headerForm("Addresses", 120, 137, 1600)).toBe("short");
  });
  it("shows the icon and the count when the word does not fit", () => {
    expect(headerForm("Endpoints", 12, 80)).toBe("short");
    expect(headerForm("Collections", 12, 90)).toBe("short");
  });
  it("shows nothing when not even the icon and the count fit", () => {
    expect(headerForm("Endpoints", 12, 24)).toBe("none");
  });
  it("needs more room for more digits", () => {
    expect(headerForm("Files", 5, 90)).toBe("full");
    expect(headerForm("Findings", 12345, 90)).toBe("short");
  });
  it("never gives the full form for a width in which the old header showed END... 12", () => {
    // A header of 60 px used to show a cut word. It now shows the icon.
    expect(headerForm("Endpoints", 12, 60)).toBe("short");
  });
});
