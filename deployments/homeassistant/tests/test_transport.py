"""Exercise the native integration HTTP transport on loopback."""

import asyncio
from importlib.util import module_from_spec, spec_from_file_location
from pathlib import Path
import unittest

from aiohttp import ClientSession, web
from aiohttp.test_utils import TestServer

api_file = Path(__file__).parents[1] / "custom_components" / "openquasar" / "api.py"
spec = spec_from_file_location("openquasar_api", api_file)
transport = module_from_spec(spec)
spec.loader.exec_module(transport)


class TransportTest(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.requests = []
        self.event_sent = asyncio.Event()
        app = web.Application()
        app.router.add_get(transport.DISCOVERY, self.snapshot)
        app.router.add_post(transport.DISCOVERY + "/services", self.command)
        app.router.add_get(transport.DISCOVERY + "/events", self.events)
        self.server = TestServer(app)
        await self.server.start_server()
        self.addAsyncCleanup(self.server.close)
        session = await self.enterAsyncContext(ClientSession())
        self.api = transport.OpenQuasarAPI(session, str(self.server.make_url("/")), "lab-token")

    async def snapshot(self, request):
        self.assertEqual(request.headers.get("Authorization"), "Bearer lab-token")
        return web.json_response({
            "integration": "openquasar_rest",
            "devices": [{"id": "room", "online": True, "state": {"volume": 25}}],
        })

    async def command(self, request):
        self.assertEqual(request.headers.get("Authorization"), "Bearer lab-token")
        body = await request.json()
        self.requests.append(body)
        return web.json_response({"status": "ok" if body["service"] == "volume_set" else "error"})

    async def events(self, request):
        self.assertEqual(request.headers.get("Authorization"), "Bearer lab-token")
        response = web.StreamResponse(headers={"Content-Type": "text/event-stream"})
        await response.prepare(request)
        await response.write(b"event: command.sent\ndata: {}\n\n")
        await response.write(b"event: state.updated\ndata: {}\n\n")
        self.event_sent.set()
        return response

    async def test_state_command_and_device_error(self):
        snapshot = await self.api.snapshot()
        self.assertEqual(snapshot["room"]["state"]["volume"], 25)
        await self.api.service("room", "volume_set", {"volume": 42})
        self.assertEqual(self.requests, [
            {"device_id": "room", "service": "volume_set", "data": {"volume": 42}},
        ])
        with self.assertRaisesRegex(ValueError, "rejected"):
            await self.api.service("room", "media_pause")

    async def test_sse_refresh_and_cancel(self):
        refreshed = asyncio.Queue()
        task = asyncio.create_task(self.api.watch(lambda: refreshed.put("state")))
        try:
            await asyncio.wait_for(self.event_sent.wait(), 3)
            self.assertEqual(await asyncio.wait_for(refreshed.get(), 3), "state")
            self.assertTrue(refreshed.empty())
        finally:
            task.cancel()
            with self.assertRaises(asyncio.CancelledError):
                await task

    def test_requires_tls_for_remote_credentials(self):
        with self.assertRaises(ValueError):
            transport.normalize_url("http://192.168.1.10")
        with self.assertRaises(ValueError):
            transport.normalize_url("https://person:secret@example.invalid")
        self.assertEqual(transport.normalize_url("https://example.invalid/"), "https://example.invalid")
