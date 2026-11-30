import {defineConfig} from '@playwright/test';

const executablePath = process.env.OQ_CHROMIUM;
export default defineConfig({
  testDir:'./tests',
  testMatch:'**/*.spec.ts',
  use:{
    baseURL:'http://127.0.0.1:4184',
    launchOptions: executablePath ? {executablePath} : undefined,
  },
  webServer:{command:'npm run dev -- --port 4184 --strictPort',url:'http://127.0.0.1:4184',reuseExistingServer:false},
});
