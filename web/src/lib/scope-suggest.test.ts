// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import { mergeAuthorizedScopeRules, suggestScopeRulesFromText } from "./scope-suggest";

describe("suggestScopeRulesFromText", () => {
  it("extracts and normalizes explicit HTTP(S) URLs to allow host and wildcard rules", () => {
    const result = suggestScopeRulesFromText("Test login flow at https://RefUseless.com/login?next=/dashboard.");
    expect(result).toEqual({
      rules: ["allow refuseless.com"],
      primaryLabel: "refuseless.com",
      source: "allow refuseless.com",
      wildcardRules: ["allow refuseless.com", "allow *.refuseless.com"],
      wildcardSource: "allow refuseless.com\nallow *.refuseless.com",
      wildcardLabel: "refuseless.com + subdomains",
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
      wildcardRules: ["allow acme.example", "allow *.acme.example", "allow 10.20.0.0/16", "allow 192.168.1.42"],
      wildcardSource: "allow acme.example\nallow *.acme.example\nallow 10.20.0.0/16\nallow 192.168.1.42",
      wildcardLabel: "acme.example + subdomains (+2)",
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
      wildcardRules: ["allow refuseless.com", "allow *.refuseless.com"],
      wildcardSource: "allow refuseless.com\nallow *.refuseless.com",
      wildcardLabel: "refuseless.com + subdomains",
    });
  });

  it("collapses multiple subdomains of the same apex into deduplicated wildcard rules", () => {
    const result = suggestScopeRulesFromText(
      "Check www.refuseless.com, docs.refuseless.com, and api.refuseless.com endpoints.",
    );
    expect(result).toEqual({
      rules: ["allow www.refuseless.com", "allow docs.refuseless.com", "allow api.refuseless.com"],
      primaryLabel: "www.refuseless.com (+2)",
      source: "allow www.refuseless.com\nallow docs.refuseless.com\nallow api.refuseless.com",
      wildcardRules: ["allow refuseless.com", "allow *.refuseless.com"],
      wildcardSource: "allow refuseless.com\nallow *.refuseless.com",
      wildcardLabel: "refuseless.com + subdomains",
    });
  });

  it("handles multi-part ccSLDs as 3-label registrable domains and never wildcards bare public suffixes", () => {
    const result = suggestScopeRulesFromText(
      [
        "https://api.shop.co.uk/v1",
        "portal.bank.com.au",
        "www.corp.co.id",
        "docs.ngo.or.id",
        "sso.univ.ac.id",
        "svc.ministry.go.id",
        "app.studio.co.jp",
        "pay.retail.com.br",
        "auth.fin.com.sg",
      ].join(" "),
    );
    expect(result.wildcardRules).toEqual([
      "allow shop.co.uk",
      "allow *.shop.co.uk",
      "allow bank.com.au",
      "allow *.bank.com.au",
      "allow corp.co.id",
      "allow *.corp.co.id",
      "allow ngo.or.id",
      "allow *.ngo.or.id",
      "allow univ.ac.id",
      "allow *.univ.ac.id",
      "allow ministry.go.id",
      "allow *.ministry.go.id",
      "allow studio.co.jp",
      "allow *.studio.co.jp",
      "allow retail.com.br",
      "allow *.retail.com.br",
      "allow fin.com.sg",
      "allow *.fin.com.sg",
    ]);
    expect(result.wildcardLabel).toBe("shop.co.uk + subdomains (+8)");

    const bareSuffix = suggestScopeRulesFromText("Check https://co.uk/status and https://com/health");
    expect(bareSuffix.wildcardRules).toEqual([]);
    expect(bareSuffix.wildcardSource).toBe("");
    expect(bareSuffix.wildcardLabel).toBe("");
  });

  it("returns empty wildcard fields when only IPs/CIDRs are detected or wildcard rules already match source", () => {
    const ipOnly = suggestScopeRulesFromText("Scan 10.0.0.5 and 192.168.1.0/24.");
    expect(ipOnly).toEqual({
      rules: ["allow 10.0.0.5", "allow 192.168.1.0/24"],
      primaryLabel: "10.0.0.5 (+1)",
      source: "allow 10.0.0.5\nallow 192.168.1.0/24",
      wildcardRules: [],
      wildcardSource: "",
      wildcardLabel: "",
    });

    const alreadyWildcard = suggestScopeRulesFromText("Authorize refuseless.com and *.refuseless.com");
    expect(alreadyWildcard).toEqual({
      rules: ["allow refuseless.com", "allow *.refuseless.com"],
      primaryLabel: "refuseless.com (+1)",
      source: "allow refuseless.com\nallow *.refuseless.com",
      wildcardRules: [],
      wildcardSource: "",
      wildcardLabel: "",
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
      wildcardRules: [],
      wildcardSource: "",
      wildcardLabel: "",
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
      wildcardRules: ["allow example.org", "allow *.example.org", "allow 10.0.0.5"],
      wildcardSource: "allow example.org\nallow *.example.org\nallow 10.0.0.5",
      wildcardLabel: "example.org + subdomains (+1)",
    });
  });

  it("returns empty suggestion for empty or whitespace-only text", () => {
    const empty = {
      rules: [],
      primaryLabel: "",
      source: "",
      wildcardRules: [],
      wildcardSource: "",
      wildcardLabel: "",
    };
    expect(suggestScopeRulesFromText("")).toEqual(empty);
    expect(suggestScopeRulesFromText("   \n\t  ")).toEqual(empty);
  });
});

describe("mergeAuthorizedScopeRules", () => {
  it("writes new rules cleanly when existing scope is empty or whitespace", () => {
    expect(mergeAuthorizedScopeRules("", ["allow refuseless.com", "allow *.refuseless.com"])).toEqual({
      source: "allow refuseless.com\nallow *.refuseless.com",
      added: ["allow refuseless.com", "allow *.refuseless.com"],
    });
    expect(mergeAuthorizedScopeRules("  \n\t ", ["allow api.refuseless.com"])).toEqual({
      source: "allow api.refuseless.com",
      added: ["allow api.refuseless.com"],
    });
  });

  it("appends only missing rules without clobbering existing comments or rules", () => {
    const existing = "# Primary scope\nALLOW   RefUseless.com # main site\ndeny admin.refuseless.com\n";
    const merged = mergeAuthorizedScopeRules(existing, [
      "allow refuseless.com",
      "allow api.refuseless.com",
      "ALLOW api.refuseless.com",
      "allow *.refuseless.com",
    ]);
    expect(merged).toEqual({
      source:
        "# Primary scope\nALLOW   RefUseless.com # main site\ndeny admin.refuseless.com\nallow api.refuseless.com\nallow *.refuseless.com",
      added: ["allow api.refuseless.com", "allow *.refuseless.com"],
    });
  });

  it("returns existing source unchanged when all rules are already covered", () => {
    const existing = "# Keep verbatim\nallow refuseless.com\nallow api.refuseless.com\n";
    expect(mergeAuthorizedScopeRules(existing, ["ALLOW refuseless.com", "  allow   api.refuseless.com "])).toEqual({
      source: existing,
      added: [],
    });
  });
});
