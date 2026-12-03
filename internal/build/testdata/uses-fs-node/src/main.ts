import { readFileSync } from "node:fs";

export default function main(): unknown {
	return readFileSync("/etc/passwd");
}
