import fs from "fs";

export default function main(): unknown {
	return fs.readFileSync("/etc/passwd");
}
