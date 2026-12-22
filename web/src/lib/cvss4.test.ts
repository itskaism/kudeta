// SPDX-License-Identifier: AGPL-3.0-or-later

import { describe, expect, it } from "vitest";

import {
  type Cvss4BaseMetrics,
  calculateCvss4Base,
  defaultCvss4MetricsForSeverity,
  extractCvss4Vector,
  formatCvss4Vector,
  parseCvss4Vector,
} from "./cvss4";

describe("CVSS 4.0 Base Score calculator", () => {
  const referenceVectors: Array<{
    name: string;
    vector: string;
    expectedScore: number;
    expectedSeverity: "None" | "Low" | "Medium" | "High" | "Critical";
    expectedMacroVector: string;
  }> = [
    {
      name: "All impacts None scores 0.0 None",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:N/VI:N/VA:N/SC:N/SI:N/SA:N",
      expectedScore: 0.0,
      expectedSeverity: "None",
      expectedMacroVector: "002201",
    },
    {
      name: "Maximum severity vector scores 10.0 Critical",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:H/SI:H/SA:H",
      expectedScore: 10.0,
      expectedSeverity: "Critical",
      expectedMacroVector: "000100",
    },
    {
      name: "Unauthenticated RCE confined to vulnerable system scores 9.3 Critical",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 9.3,
      expectedSeverity: "Critical",
      expectedMacroVector: "000200",
    },
    {
      name: "Network High confidentiality disclosure with EQ3 interpolation scores 8.7 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:N/VA:N/SC:N/SI:N/SA:N",
      expectedScore: 8.7,
      expectedSeverity: "High",
      expectedMacroVector: "001200",
    },
    {
      name: "Network High confidentiality with low VI/VA scores 8.8 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:L/VA:L/SC:L/SI:L/SA:L",
      expectedScore: 8.8,
      expectedSeverity: "High",
      expectedMacroVector: "001200",
    },
    {
      name: "Authenticated low-privilege remote compromise scores 8.7 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 8.7,
      expectedSeverity: "High",
      expectedMacroVector: "100200",
    },
    {
      name: "Authenticated high-privilege remote compromise with EQ1 interpolation scores 8.6 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:H/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 8.6,
      expectedSeverity: "High",
      expectedMacroVector: "100200",
    },
    {
      name: "Active user interaction remote compromise with EQ1 interpolation scores 8.6 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:A/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 8.6,
      expectedSeverity: "High",
      expectedMacroVector: "100200",
    },
    {
      name: "Local privilege escalation with EQ1 interpolation scores 8.5 High",
      vector: "CVSS:4.0/AV:L/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 8.5,
      expectedSeverity: "High",
      expectedMacroVector: "100200",
    },
    {
      name: "Cisco ASA CVE-2022-20759 official FIRST example scores 7.7 High",
      vector: "CVSS:4.0/AV:N/AC:L/AT:P/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N",
      expectedScore: 7.7,
      expectedSeverity: "High",
      expectedMacroVector: "110200",
    },
    {
      name: "Network low confidentiality leak scores 6.9 Medium",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:L/VI:N/VA:N/SC:N/SI:N/SA:N",
      expectedScore: 6.9,
      expectedSeverity: "Medium",
      expectedMacroVector: "002201",
    },
    {
      name: "Reflected XSS with passive interaction and subsequent impact scores 5.3 Medium",
      vector: "CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:P/VC:N/VI:N/VA:N/SC:L/SI:L/SA:N",
      expectedScore: 5.3,
      expectedSeverity: "Medium",
      expectedMacroVector: "102201",
    },
    {
      name: "Adjacent conditional low subsequent leak scores 2.3 Low",
      vector: "CVSS:4.0/AV:A/AC:L/AT:P/PR:N/UI:N/VC:N/VI:N/VA:N/SC:L/SI:N/SA:N",
      expectedScore: 2.3,
      expectedSeverity: "Low",
      expectedMacroVector: "112201",
    },
    {
      name: "Heavily constrained local low impact scores 1.0 Low",
      vector: "CVSS:4.0/AV:L/AC:H/AT:P/PR:H/UI:A/VC:L/VI:N/VA:N/SC:N/SI:N/SA:N",
      expectedScore: 1.0,
      expectedSeverity: "Low",
      expectedMacroVector: "212201",
    },
  ];

  for (const testCase of referenceVectors) {
    it(testCase.name, () => {
      const metrics = parseCvss4Vector(testCase.vector);
      expect(metrics).not.toBeNull();
      const result = calculateCvss4Base(metrics as Cvss4BaseMetrics);
      expect(result.score).toBe(testCase.expectedScore);
      expect(result.severity).toBe(testCase.expectedSeverity);
      expect(result.macroVector).toBe(testCase.expectedMacroVector);
      expect(result.vector).toBe(testCase.vector);
    });
  }

  it("round-trips formatCvss4Vector and parseCvss4Vector", () => {
    const metrics: Cvss4BaseMetrics = {
      AV: "A",
      AC: "H",
      AT: "P",
      PR: "L",
      UI: "A",
      VC: "H",
      VI: "L",
      VA: "N",
      SC: "L",
      SI: "H",
      SA: "L",
    };
    const formatted = formatCvss4Vector(metrics);
    expect(formatted).toBe("CVSS:4.0/AV:A/AC:H/AT:P/PR:L/UI:A/VC:H/VI:L/VA:N/SC:L/SI:H/SA:L");
    expect(parseCvss4Vector(formatted)).toEqual(metrics);
  });

  it("rejects malformed, incomplete, duplicate, or invalid metric values", () => {
    expect(parseCvss4Vector("CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:H/I:H/A:H")).toBeNull();
    expect(parseCvss4Vector("CVSS:4.0/AV:N/AC:L/AT:N")).toBeNull();
    expect(parseCvss4Vector("CVSS:4.0/AV:Z/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N")).toBeNull();
    expect(parseCvss4Vector("CVSS:4.0/AV:N/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N")).toBeNull();
    expect(parseCvss4Vector("CVSS:4.0/AV:N/AC:L/AT:N/PR:N/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N/FOO:B")).toBeNull();
  });

  it("extracts valid CVSS 4.0 vectors embedded in finding text", () => {
    const report =
      "Impact assessment: CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N (8.7 High) verified.";
    expect(extractCvss4Vector(report)).toBe("CVSS:4.0/AV:N/AC:L/AT:N/PR:L/UI:N/VC:H/VI:H/VA:H/SC:N/SI:N/SA:N");
    expect(extractCvss4Vector("Invalid CVSS:4.0/AV:Z/AC:L text only")).toBeNull();
    expect(extractCvss4Vector("")).toBeNull();
    expect(extractCvss4Vector(undefined)).toBeNull();
  });

  it("provides sensible severity-matched default base metrics", () => {
    expect(calculateCvss4Base(defaultCvss4MetricsForSeverity("critical")).severity).toBe("Critical");
    expect(calculateCvss4Base(defaultCvss4MetricsForSeverity("high")).severity).toBe("High");
    expect(calculateCvss4Base(defaultCvss4MetricsForSeverity("medium")).severity).toBe("Medium");
    expect(calculateCvss4Base(defaultCvss4MetricsForSeverity("low")).severity).toBe("Low");
  });
});
