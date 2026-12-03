import { defineConfig } from 'vitest/config';
import react from '@vitejs/plugin-react';
const target = process.env.SMUSH_DEV_SERVER || 'http://127.0.0.1:8080';
export default defineConfig({base:'/',plugins:[react()],server:{host:'127.0.0.1',proxy:{'/api':target,'/healthz':target}},build:{outDir:'dist',assetsInlineLimit:0,sourcemap:false},test:{environment:'jsdom',include:['test/**/*.test.{ts,tsx}','src/**/*.test.{ts,tsx}']}});
