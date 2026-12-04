const run = async (_input, ctx) => {
  await ctx.db.set(`attempt/${ctx.job.id}/${ctx.job.attempt}`, true);
  const until = Date.now() + 3000;
  while (Date.now() < until) {}
  return {done: true};
};
globalThis.__smushBackend = {
  jobs: {"slow.safe": run, "slow.unsafe": run},
  handle: async (req, ctx) => ({status: 200, body: {
    first: await ctx.db.get(`attempt/${req.path.split('/').pop()}/1`),
    second: await ctx.db.get(`attempt/${req.path.split('/').pop()}/2`)
  }})
};
