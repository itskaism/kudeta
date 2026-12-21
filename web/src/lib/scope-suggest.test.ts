// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import { suggestScopeRulesFromText } from "./scope-suggest";

describe("suggestScopeRulesFromText", () => {
  it("extracts and normalizes explicit HTTP(S) URLs to allow host rules", () => {
    const result = suggestScopeRulesFromText("Test login flow at https://RefUseless.com/login?next=/dashboard.");
    expect(result).toEqual({
      rules: ["allow refuseless.com"],
      primaryLabel: "refuseless.com",
      source: "allow refuseless.com",
    });
  });

  it("extracts bare hostnames, wildcards, IPv4 addresses, and CIDRs in order", () => {
    const result = suggestScopeRulesFromText(
      "Audit staging.acme.example, *.api.acme.example, 10.20.0.0/16, and 192.168.1.42 for auth bypasses.",
    );
    expect(result).toEqual({
      rules: ["allow staging.acme.example", "allow *.api.acme.example", "allow 10.20.0.0/16", "allow 192.168.1.42"],
      primaryLabel: "staging.acme.example (+3)",
      source: "allow staging.acme.example\nallow *.api.acme.example\nallow 10.20.0.0/16\nallow 192.168.1.42",
    });
  });

  it("deduplicates repeated targets across URLs and bare host mentions", () => {
    const result = suggestScopeRulesFromText(
      "Start at https://refuseless.com/login then inspect refuseless.com/api/v1 and https://REFUSELESS.COM:8443/admin",
    );
    expect(result).toEqual({
      rules: ["allow refuseless.com"],
      primaryLabel: "refuseless.com",
      source: "allow refuseless.com",
    });
  });

  it("skips common file extensions, version strings, paths, code expressions, and emails", () => {
    const result = suggestScopeRulesFromText(
      [
        "Review config.json, app.ts, bundle.min.js, screenshot.png, README.md, deploy.sh, and uploads/report.pdf.",
        "Ignore v1.2, v2.0.1, node18.2, 1.2.3, window.location, Object.keys, and alice@gmail.com.",
        "Also ignore invalid IPs like 999.1.1.1 or 10.0.0.1/40.",
      ].join("\n"),
    );
    expect(result).toEqual({
      rules: [],
      primaryLabel: "",
      source: "",
    });
  });

  it("extracts URL hosts even when the URL path contains filenames or version numbers", () => {
    const result = suggestScopeRulesFromText(
      "Inspect https://portal.example.org/static/app.js and http://10.0.0.5:8080/v1.2/status.json",
    );
    expect(result).toEqual({
      rules: ["allow portal.example.org", "allow 10.0.0.5"],
      primaryLabel: "portal.example.org (+1)",
      source: "allow portal.example.org\nallow 10.0.0.5",
    });
  });

  it("returns empty suggestion for empty or whitespace-only text", () => {
    expect(suggestScopeRulesFromText("")).toEqual({ rules: [], primaryLabel: "", source: "" });
    expect(suggestScopeRulesFromText("   \n\t  ")).toEqual({ rules: [], primaryLabel: "", source: "" });
  });
});
