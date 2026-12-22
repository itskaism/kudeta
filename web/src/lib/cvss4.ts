// SPDX-License-Identifier: AGPL-3.0-or-later
// Official FIRST CVSS v4.0 Base Score calculator, parser, and formatter.

export type Cvss4AV = "N" | "A" | "L" | "P";
export type Cvss4AC = "L" | "H";
export type Cvss4AT = "N" | "P";
export type Cvss4PR = "N" | "L" | "H";
export type Cvss4UI = "N" | "P" | "A";
export type Cvss4Impact = "H" | "L" | "N";

export interface Cvss4BaseMetrics {
  AV: Cvss4AV;
  AC: Cvss4AC;
  AT: Cvss4AT;
  PR: Cvss4PR;
  UI: Cvss4UI;
  VC: Cvss4Impact;
  VI: Cvss4Impact;
  VA: Cvss4Impact;
  SC: Cvss4Impact;
  SI: Cvss4Impact;
  SA: Cvss4Impact;
}

export type Cvss4MetricKey = keyof Cvss4BaseMetrics;
export type Cvss4Severity = "None" | "Low" | "Medium" | "High" | "Critical";

export interface Cvss4Result {
  score: number;
  severity: Cvss4Severity;
  vector: string;
  macroVector: string;
}

export interface Cvss4MetricOption<V extends string = string> {
  value: V;
  label: string;
  description: string;
}

export interface Cvss4MetricDefinition<K extends Cvss4MetricKey = Cvss4MetricKey> {
  key: K;
  label: string;
  group: "exploitability" | "vulnerable" | "subsequent";
  options: readonly Cvss4MetricOption<Cvss4BaseMetrics[K]>[];
}

export const CVSS4_METRIC_ORDER: readonly Cvss4MetricKey[] = [
  "AV",
  "AC",
  "AT",
  "PR",
  "UI",
  "VC",
  "VI",
  "VA",
  "SC",
  "SI",
  "SA",
] as const;

export const CVSS4_METRIC_DEFINITIONS: readonly Cvss4MetricDefinition[] = [
  {
    key: "AV",
    label: "Attack Vector",
    group: "exploitability",
    options: [
      { value: "N", label: "Network", description: "Remotely exploitable over the network" },
      { value: "A", label: "Adjacent", description: "Limited to the same logical or physical network" },
      { value: "L", label: "Local", description: "Requires local access or user-assisted execution" },
      { value: "P", label: "Physical", description: "Requires physical interaction with the target" },
    ],
  },
  {
    key: "AC",
    label: "Attack Complexity",
    group: "exploitability",
    options: [
      { value: "L", label: "Low", description: "No special attack conditions required" },
      { value: "H", label: "High", description: "Requires bypassing protections or complex preparation" },
    ],
  },
  {
    key: "AT",
    label: "Attack Requirements",
    group: "exploitability",
    options: [
      { value: "N", label: "None", description: "No deployment or execution prerequisites" },
      { value: "P", label: "Present", description: "Depends on specific deployment or race conditions" },
    ],
  },
  {
    key: "PR",
    label: "Privileges Required",
    group: "exploitability",
    options: [
      { value: "N", label: "None", description: "Unauthenticated attacker" },
      { value: "L", label: "Low", description: "Requires basic user privileges" },
      { value: "H", label: "High", description: "Requires administrative or elevated privileges" },
    ],
  },
  {
    key: "UI",
    label: "User Interaction",
    group: "exploitability",
    options: [
      { value: "N", label: "None", description: "No human user interaction required" },
      { value: "P", label: "Passive", description: "Passive user action such as visiting a page" },
      { value: "A", label: "Active", description: "Specific conscious user action such as clicking a prompt" },
    ],
  },
  {
    key: "VC",
    label: "Confidentiality",
    group: "vulnerable",
    options: [
      { value: "H", label: "High", description: "Total or severe data disclosure on vulnerable system" },
      { value: "L", label: "Low", description: "Restricted data disclosure on vulnerable system" },
      { value: "N", label: "None", description: "No confidentiality impact on vulnerable system" },
    ],
  },
  {
    key: "VI",
    label: "Integrity",
    group: "vulnerable",
    options: [
      { value: "H", label: "High", description: "Total loss of integrity on vulnerable system" },
      { value: "L", label: "Low", description: "Restricted modification on vulnerable system" },
      { value: "N", label: "None", description: "No integrity impact on vulnerable system" },
    ],
  },
  {
    key: "VA",
    label: "Availability",
    group: "vulnerable",
    options: [
      { value: "H", label: "High", description: "Total loss of availability on vulnerable system" },
      { value: "L", label: "Low", description: "Reduced performance or partial interruption" },
      { value: "N", label: "None", description: "No availability impact on vulnerable system" },
    ],
  },
  {
    key: "SC",
    label: "Confidentiality",
    group: "subsequent",
    options: [
      { value: "H", label: "High", description: "Total disclosure on subsequent systems" },
      { value: "L", label: "Low", description: "Restricted disclosure on subsequent systems" },
      { value: "N", label: "None", description: "No confidentiality impact on subsequent systems" },
    ],
  },
  {
    key: "SI",
    label: "Integrity",
    group: "subsequent",
    options: [
      { value: "H", label: "High", description: "Total integrity loss on subsequent systems" },
      { value: "L", label: "Low", description: "Restricted integrity loss on subsequent systems" },
      { value: "N", label: "None", description: "No integrity impact on subsequent systems" },
    ],
  },
  {
    key: "SA",
    label: "Availability",
    group: "subsequent",
    options: [
      { value: "H", label: "High", description: "Total availability loss on subsequent systems" },
      { value: "L", label: "Low", description: "Restricted availability loss on subsequent systems" },
      { value: "N", label: "None", description: "No availability impact on subsequent systems" },
    ],
  },
] as const;

const VALID_METRIC_VALUES: Record<Cvss4MetricKey, readonly string[]> = {
  AV: ["N", "A", "L", "P"],
  AC: ["L", "H"],
  AT: ["N", "P"],
  PR: ["N", "L", "H"],
  UI: ["N", "P", "A"],
  VC: ["H", "L", "N"],
  VI: ["H", "L", "N"],
  VA: ["H", "L", "N"],
  SC: ["H", "L", "N"],
  SI: ["H", "L", "N"],
  SA: ["H", "L", "N"],
};

// Optional CVSS v4.0 Threat, Environmental, and Supplemental metric keys allowed during parsing.
const OPTIONAL_CVSS4_KEYS = new Set([
  "E",
  "CR",
  "IR",
  "AR",
  "MAV",
  "MAC",
  "MAT",
  "MPR",
  "MUI",
  "MVC",
  "MVI",
  "MVA",
  "MSC",
  "MSI",
  "MSA",
  "S",
  "AU",
  "R",
  "V",
  "RE",
  "U",
]);

// Official FIRST CVSS v4.0 MacroVector lookup table covering all Base Score combinations
// (EQ1 in {0,1,2}, EQ2 in {0,1}, EQ3/EQ6 in {00,01,10,11,21}, EQ4 in {1,2}, EQ5 in {0,1}).
const CVSS4_LOOKUP: Record<string, number> = {
  "000100": 10.0,
  "000101": 9.6,
  "000110": 9.3,
  "000111": 8.7,
  "000200": 9.3,
  "000201": 9.0,
  "000210": 8.9,
  "000211": 8.0,
  "001100": 9.3,
  "001101": 9.2,
  "001110": 8.9,
  "001111": 8.1,
  "001200": 8.8,
  "001201": 8.0,
  "001210": 7.8,
  "001211": 7.0,
  "002101": 7.9,
  "002111": 6.9,
  "002201": 6.9,
  "002211": 5.5,

  "010100": 9.5,
  "010101": 9.1,
  "010110": 9.0,
  "010111": 8.3,
  "010200": 9.2,
  "010201": 8.1,
  "010210": 8.2,
  "010211": 7.1,
  "011100": 9.2,
  "011101": 8.2,
  "011110": 8.0,
  "011111": 7.2,
  "011200": 8.4,
  "011201": 7.0,
  "011210": 7.1,
  "011211": 5.2,
  "012101": 7.1,
  "012111": 5.2,
  "012201": 6.3,
  "012211": 2.9,

  "100100": 9.4,
  "100101": 8.9,
  "100110": 8.6,
  "100111": 7.4,
  "100200": 8.7,
  "100201": 7.5,
  "100210": 7.4,
  "100211": 6.3,
  "101100": 8.6,
  "101101": 7.6,
  "101110": 7.4,
  "101111": 5.8,
  "101200": 7.2,
  "101201": 5.7,
  "101210": 5.7,
  "101211": 5.2,
  "102101": 6.5,
  "102111": 5.8,
  "102201": 5.3,
  "102211": 2.1,

  "110100": 9.0,
  "110101": 7.7,
  "110110": 7.5,
  "110111": 6.2,
  "110200": 7.7,
  "110201": 6.6,
  "110210": 6.8,
  "110211": 5.9,
  "111100": 7.4,
  "111101": 5.9,
  "111110": 5.7,
  "111111": 5.7,
  "111200": 6.1,
  "111201": 5.2,
  "111210": 5.7,
  "111211": 2.9,
  "112101": 5.8,
  "112111": 2.6,
  "112201": 2.3,
  "112211": 1.3,

  "200100": 8.6,
  "200101": 7.4,
  "200110": 7.4,
  "200111": 6.1,
  "200200": 7.0,
  "200201": 5.4,
  "200210": 5.2,
  "200211": 4.0,
  "201100": 7.2,
  "201101": 5.7,
  "201110": 5.5,
  "201111": 4.1,
  "201200": 5.3,
  "201201": 3.6,
  "201210": 3.4,
  "201211": 1.9,
  "202101": 4.7,
  "202111": 2.1,
  "202201": 2.4,
  "202211": 0.9,

  "210100": 7.3,
  "210101": 5.5,
  "210110": 5.9,
  "210111": 4.0,
  "210200": 5.4,
  "210201": 4.3,
  "210210": 4.5,
  "210211": 2.2,
  "211100": 6.1,
  "211101": 5.1,
  "211110": 4.8,
  "211111": 1.8,
  "211200": 4.6,
  "211201": 1.8,
  "211210": 1.7,
  "211211": 0.7,
  "212101": 2.4,
  "212111": 1.2,
  "212201": 1.0,
  "212211": 0.3,
};

const STEP = 0.1;

const AV_LEVELS: Record<Cvss4AV, number> = { N: 0.0, A: 0.1, L: 0.2, P: 0.3 };
const PR_LEVELS: Record<Cvss4PR, number> = { N: 0.0, L: 0.1, H: 0.2 };
const UI_LEVELS: Record<Cvss4UI, number> = { N: 0.0, P: 0.1, A: 0.2 };
const AC_LEVELS: Record<Cvss4AC, number> = { L: 0.0, H: 0.1 };
const AT_LEVELS: Record<Cvss4AT, number> = { N: 0.0, P: 0.1 };
const V_IMPACT_LEVELS: Record<Cvss4Impact, number> = { H: 0.0, L: 0.1, N: 0.2 };
const S_IMPACT_LEVELS: Record<Cvss4Impact, number> = { H: 0.1, L: 0.2, N: 0.3 };

// Maximum severity step depth per Equivalence Set (from FIRST CVSS v4.0 spec).
const MAX_SEVERITY_EQ1: Record<number, number> = { 0: 1, 1: 4, 2: 5 };
const MAX_SEVERITY_EQ2: Record<number, number> = { 0: 1, 1: 2 };
const MAX_SEVERITY_EQ3_EQ6: Record<number, Record<number, number>> = {
  0: { 0: 7, 1: 6 },
  1: { 0: 8, 1: 8 },
  2: { 1: 10 },
};
const MAX_SEVERITY_EQ4: Record<number, number> = { 0: 6, 1: 5, 2: 4 };
const MAX_SEVERITY_EQ5: Record<number, number> = { 0: 1, 1: 1, 2: 1 };

const MAX_COMPOSED_EQ1: Record<number, readonly Pick<Cvss4BaseMetrics, "AV" | "PR" | "UI">[]> = {
  0: [{ AV: "N", PR: "N", UI: "N" }],
  1: [
    { AV: "A", PR: "N", UI: "N" },
    { AV: "N", PR: "L", UI: "N" },
    { AV: "N", PR: "N", UI: "P" },
  ],
  2: [
    { AV: "P", PR: "N", UI: "N" },
    { AV: "A", PR: "L", UI: "P" },
  ],
};

const MAX_COMPOSED_EQ2: Record<number, readonly Pick<Cvss4BaseMetrics, "AC" | "AT">[]> = {
  0: [{ AC: "L", AT: "N" }],
  1: [
    { AC: "H", AT: "N" },
    { AC: "L", AT: "P" },
  ],
};

// For Base scoring (CR=IR=AR=X -> H), only (eq3,eq6) pairs (0,0), (1,0), and (2,1) occur.
const MAX_COMPOSED_EQ3_BASE: Record<number, readonly Pick<Cvss4BaseMetrics, "VC" | "VI" | "VA">[]> = {
  0: [{ VC: "H", VI: "H", VA: "H" }],
  1: [
    { VC: "L", VI: "H", VA: "H" },
    { VC: "H", VI: "L", VA: "H" },
  ],
  2: [{ VC: "L", VI: "L", VA: "L" }],
};

const MAX_COMPOSED_EQ4: Record<number, readonly Pick<Cvss4BaseMetrics, "SC" | "SI" | "SA">[]> = {
  1: [{ SC: "H", SI: "H", SA: "H" }],
  2: [{ SC: "L", SI: "L", SA: "L" }],
};

function roundToDecimal(value: number): number {
  const EPSILON = 1e-6;
  return Math.floor((value + EPSILON) * 10 + 0.5) / 10;
}

export function formatCvss4Vector(metrics: Cvss4BaseMetrics): string {
  const parts = CVSS4_METRIC_ORDER.map((key) => `${key}:${metrics[key]}`);
  return `CVSS:4.0/${parts.join("/")}`;
}

export function parseCvss4Vector(vector: string): Cvss4BaseMetrics | null {
  const trimmed = vector.trim();
  if (!trimmed.startsWith("CVSS:4.0/")) return null;
  const tokens = trimmed.slice("CVSS:4.0/".length).split("/");
  if (tokens.length < CVSS4_METRIC_ORDER.length) return null;

  const seen = new Set<string>();
  const parsed: Partial<Record<Cvss4MetricKey, string>> = {};

  for (const token of tokens) {
    const colon = token.indexOf(":");
    if (colon <= 0 || colon === token.length - 1) return null;
    const key = token.slice(0, colon);
    const value = token.slice(colon + 1);
    if (seen.has(key)) return null;
    seen.add(key);

    if (key in VALID_METRIC_VALUES) {
      const metricKey = key as Cvss4MetricKey;
      if (!VALID_METRIC_VALUES[metricKey].includes(value)) return null;
      parsed[metricKey] = value;
    } else if (!OPTIONAL_CVSS4_KEYS.has(key)) {
      return null;
    }
  }

  for (const key of CVSS4_METRIC_ORDER) {
    if (!parsed[key]) return null;
  }

  return parsed as unknown as Cvss4BaseMetrics;
}

const CVSS4_VECTOR_PATTERN = /CVSS:4\.0(?:\/[A-Z]{1,3}:[A-Za-z]+){11,}/g;

export function extractCvss4Vector(text: string | null | undefined): string | null {
  if (!text) return null;
  for (const match of text.matchAll(CVSS4_VECTOR_PATTERN)) {
    const candidate = match[0];
    const parsed = parseCvss4Vector(candidate);
    if (parsed) return formatCvss4Vector(parsed);
  }
  return null;
}

export function cvss4Severity(score: number): Cvss4Severity {
  if (score <= 0) return "None";
  if (score < 4.0) return "Low";
  if (score < 7.0) return "Medium";
  if (score < 9.0) return "High";
  return "Critical";
}

function computeMacroVectorParts(metrics: Cvss4BaseMetrics) {
  let eq1: number;
  if (metrics.AV === "N" && metrics.PR === "N" && metrics.UI === "N") eq1 = 0;
  else if ((metrics.AV === "N" || metrics.PR === "N" || metrics.UI === "N") && metrics.AV !== "P") eq1 = 1;
  else eq1 = 2;

  const eq2 = metrics.AC === "L" && metrics.AT === "N" ? 0 : 1;

  let eq3: number;
  if (metrics.VC === "H" && metrics.VI === "H") eq3 = 0;
  else if (metrics.VC === "H" || metrics.VI === "H" || metrics.VA === "H") eq3 = 1;
  else eq3 = 2;

  const eq4 = metrics.SC === "H" || metrics.SI === "H" || metrics.SA === "H" ? 1 : 2;

  // Threat metric E is Not Defined (X) in Base scoring, which defaults to Attacked (A) -> EQ5 = 0.
  const eq5 = 0;

  // Environmental requirements CR/IR/AR are Not Defined (X) -> High (H) in Base scoring.
  const eq6 = metrics.VC === "H" || metrics.VI === "H" || metrics.VA === "H" ? 0 : 1;

  return { eq1, eq2, eq3, eq4, eq5, eq6 };
}

function severityDistanceEq1(metrics: Cvss4BaseMetrics, eq1: number): number {
  for (const maxVec of MAX_COMPOSED_EQ1[eq1]) {
    const dAV = AV_LEVELS[metrics.AV] - AV_LEVELS[maxVec.AV];
    const dPR = PR_LEVELS[metrics.PR] - PR_LEVELS[maxVec.PR];
    const dUI = UI_LEVELS[metrics.UI] - UI_LEVELS[maxVec.UI];
    if (dAV >= 0 && dPR >= 0 && dUI >= 0) return dAV + dPR + dUI;
  }
  return 0;
}

function severityDistanceEq2(metrics: Cvss4BaseMetrics, eq2: number): number {
  for (const maxVec of MAX_COMPOSED_EQ2[eq2]) {
    const dAC = AC_LEVELS[metrics.AC] - AC_LEVELS[maxVec.AC];
    const dAT = AT_LEVELS[metrics.AT] - AT_LEVELS[maxVec.AT];
    if (dAC >= 0 && dAT >= 0) return dAC + dAT;
  }
  return 0;
}

function severityDistanceEq3Eq6(metrics: Cvss4BaseMetrics, eq3: number): number {
  for (const maxVec of MAX_COMPOSED_EQ3_BASE[eq3]) {
    const dVC = V_IMPACT_LEVELS[metrics.VC] - V_IMPACT_LEVELS[maxVec.VC];
    const dVI = V_IMPACT_LEVELS[metrics.VI] - V_IMPACT_LEVELS[maxVec.VI];
    const dVA = V_IMPACT_LEVELS[metrics.VA] - V_IMPACT_LEVELS[maxVec.VA];
    if (dVC >= 0 && dVI >= 0 && dVA >= 0) return dVC + dVI + dVA;
  }
  return 0;
}

function severityDistanceEq4(metrics: Cvss4BaseMetrics, eq4: number): number {
  for (const maxVec of MAX_COMPOSED_EQ4[eq4]) {
    const dSC = S_IMPACT_LEVELS[metrics.SC] - S_IMPACT_LEVELS[maxVec.SC];
    const dSI = S_IMPACT_LEVELS[metrics.SI] - S_IMPACT_LEVELS[maxVec.SI];
    const dSA = S_IMPACT_LEVELS[metrics.SA] - S_IMPACT_LEVELS[maxVec.SA];
    if (dSC >= 0 && dSI >= 0 && dSA >= 0) return dSC + dSI + dSA;
  }
  return 0;
}

export function calculateCvss4Base(metrics: Cvss4BaseMetrics): Cvss4Result {
  const vector = formatCvss4Vector(metrics);
  const { eq1, eq2, eq3, eq4, eq5, eq6 } = computeMacroVectorParts(metrics);
  const macroVector = `${eq1}${eq2}${eq3}${eq4}${eq5}${eq6}`;

  // All impact metrics None always scores 0.0 (None).
  if (
    metrics.VC === "N" &&
    metrics.VI === "N" &&
    metrics.VA === "N" &&
    metrics.SC === "N" &&
    metrics.SI === "N" &&
    metrics.SA === "N"
  ) {
    return { score: 0.0, severity: "None", vector, macroVector };
  }

  const baseValue = CVSS4_LOOKUP[macroVector];
  if (baseValue === undefined) {
    return { score: 0.0, severity: "None", vector, macroVector };
  }

  const nextEq1 = CVSS4_LOOKUP[`${eq1 + 1}${eq2}${eq3}${eq4}${eq5}${eq6}`];
  const nextEq2 = CVSS4_LOOKUP[`${eq1}${eq2 + 1}${eq3}${eq4}${eq5}${eq6}`];
  const nextEq4 = CVSS4_LOOKUP[`${eq1}${eq2}${eq3}${eq4 + 1}${eq5}${eq6}`];
  const nextEq5 = CVSS4_LOOKUP[`${eq1}${eq2}${eq3}${eq4}${eq5 + 1}${eq6}`];

  let nextEq3Eq6: number | undefined;
  if (eq3 === 0 && eq6 === 0) {
    const left = CVSS4_LOOKUP[`${eq1}${eq2}${eq3 + 1}${eq4}${eq5}${eq6}`];
    const right = CVSS4_LOOKUP[`${eq1}${eq2}${eq3}${eq4}${eq5}${eq6 + 1}`];
    if (left !== undefined && right !== undefined) nextEq3Eq6 = Math.max(left, right);
    else nextEq3Eq6 = left ?? right;
  } else if (eq3 === 0 && eq6 === 1) {
    nextEq3Eq6 = CVSS4_LOOKUP[`${eq1}${eq2}${eq3 + 1}${eq4}${eq5}${eq6}`];
  } else if (eq3 === 1 && eq6 === 0) {
    nextEq3Eq6 = CVSS4_LOOKUP[`${eq1}${eq2}${eq3}${eq4}${eq5}${eq6 + 1}`];
  } else if (eq3 === 1 && eq6 === 1) {
    nextEq3Eq6 = CVSS4_LOOKUP[`${eq1}${eq2}${eq3 + 1}${eq4}${eq5}${eq6}`];
  }

  let normalizedSum = 0;
  let existingLowerCount = 0;

  if (nextEq1 !== undefined) {
    const available = baseValue - nextEq1;
    const distance = severityDistanceEq1(metrics, eq1);
    const maxDistance = MAX_SEVERITY_EQ1[eq1] * STEP;
    normalizedSum += available * (distance / maxDistance);
    existingLowerCount += 1;
  }

  if (nextEq2 !== undefined) {
    const available = baseValue - nextEq2;
    const distance = severityDistanceEq2(metrics, eq2);
    const maxDistance = MAX_SEVERITY_EQ2[eq2] * STEP;
    normalizedSum += available * (distance / maxDistance);
    existingLowerCount += 1;
  }

  if (nextEq3Eq6 !== undefined) {
    const available = baseValue - nextEq3Eq6;
    const distance = severityDistanceEq3Eq6(metrics, eq3);
    const maxDistance = MAX_SEVERITY_EQ3_EQ6[eq3][eq6] * STEP;
    normalizedSum += available * (distance / maxDistance);
    existingLowerCount += 1;
  }

  if (nextEq4 !== undefined) {
    const available = baseValue - nextEq4;
    const distance = severityDistanceEq4(metrics, eq4);
    const maxDistance = MAX_SEVERITY_EQ4[eq4] * STEP;
    normalizedSum += available * (distance / maxDistance);
    existingLowerCount += 1;
  }

  if (nextEq5 !== undefined) {
    // In Base scoring, E=A has 0 severity distance from the EQ5=0 maximum,
    // while EQ5=1 still contributes to existingLowerCount per the FIRST spec.
    const available = baseValue - nextEq5;
    const maxDistance = MAX_SEVERITY_EQ5[eq5] * STEP;
    normalizedSum += available * (0 / maxDistance);
    existingLowerCount += 1;
  }

  const meanDistance = existingLowerCount === 0 ? 0 : normalizedSum / existingLowerCount;
  const clamped = Math.max(0, Math.min(10, baseValue - meanDistance));
  const score = roundToDecimal(clamped);

  return {
    score,
    severity: cvss4Severity(score),
    vector,
    macroVector,
  };
}

const DEFAULT_METRICS_BY_SEVERITY: Record<string, Cvss4BaseMetrics> = {
  critical: {
    AV: "N",
    AC: "L",
    AT: "N",
    PR: "N",
    UI: "N",
    VC: "H",
    VI: "H",
    VA: "H",
    SC: "N",
    SI: "N",
    SA: "N",
  },
  high: {
    AV: "N",
    AC: "L",
    AT: "N",
    PR: "L",
    UI: "N",
    VC: "H",
    VI: "H",
    VA: "H",
    SC: "N",
    SI: "N",
    SA: "N",
  },
  medium: {
    AV: "N",
    AC: "L",
    AT: "N",
    PR: "N",
    UI: "P",
    VC: "N",
    VI: "N",
    VA: "N",
    SC: "L",
    SI: "L",
    SA: "N",
  },
  low: {
    AV: "A",
    AC: "L",
    AT: "P",
    PR: "N",
    UI: "N",
    VC: "N",
    VI: "N",
    VA: "N",
    SC: "L",
    SI: "N",
    SA: "N",
  },
};

const EMPTY_CVSS4_METRICS: Cvss4BaseMetrics = {
  AV: "N",
  AC: "L",
  AT: "N",
  PR: "N",
  UI: "N",
  VC: "N",
  VI: "N",
  VA: "N",
  SC: "N",
  SI: "N",
  SA: "N",
};

export function defaultCvss4MetricsForSeverity(severity: string): Cvss4BaseMetrics {
  const matched = DEFAULT_METRICS_BY_SEVERITY[severity.toLowerCase()];
  return { ...(matched ?? EMPTY_CVSS4_METRICS) };
}
