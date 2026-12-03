export async function load(name: string): Promise<unknown> {
	const mod = await import(name);
	return mod;
}

export default load;
