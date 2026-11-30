"""Run a real Home Assistant config entry against an isolated loopback station."""

import asyncio
import os
from pathlib import Path
import shutil
import tempfile
import unittest

from aiohttp import web
from aiohttp.test_utils import TestServer


@unittest.skipUnless(os.environ.get("OQ_TEST_HA_CORE") == "1", "requires Home Assistant Core")
class HomeAssistantCoreTest(unittest.IsolatedAsyncioTestCase):
    async def test_config_flow_entities_services_and_unload(self):
        from homeassistant.bootstrap import async_from_config_dict
        from homeassistant.config_entries import ConfigEntryState
        from homeassistant.core import HomeAssistant
        from homeassistant.helpers import entity_registry
        from homeassistant import loader

        command = asyncio.Queue()
        snapshot = {
            "id": "lab", "name": "Fixture Speaker", "online": True,
            "capabilities": {
                "audio.playback": True, "audio.volume": True, "audio.mute": True,
                "led.rgb": True, "display.text": False, "device.timers": True,
            },
            "state": {"volume": 25, "playing": True, "muted": False,
                      "mic_muted": True, "timers_active": 2, "alarm_ringing": False},
        }

        async def discovery(request):
            self.assertEqual(request.headers.get("Authorization"), "Bearer lab-token")
            return web.json_response({"integration": "openquasar_rest", "devices": [snapshot]})

        async def services(request):
            self.assertEqual(request.headers.get("Authorization"), "Bearer lab-token")
            call = await request.json()
            snapshot["state"]["volume"] = call["data"]["volume"]
            command.put_nowait(call)
            return web.json_response({"status": "ok"})

        async def events(request):
            return web.Response(text="event: snapshot\ndata: {}\n\n", content_type="text/event-stream")

        app = web.Application()
        base = "/api/v1/integrations/homeassistant"
        app.router.add_get(base, discovery)
        app.router.add_post(base + "/services", services)
        app.router.add_get(base + "/events", events)
        server = TestServer(app)
        await server.start_server()
        self.addAsyncCleanup(server.close)

        with tempfile.TemporaryDirectory(prefix="oq_ha_test_") as tmp:
            source = Path(__file__).parents[1] / "custom_components"
            shutil.copytree(source, Path(tmp) / "custom_components")
            hass = HomeAssistant(tmp)
            loader.async_setup(hass)
            try:
                self.assertIs(await async_from_config_dict({}, hass), hass)
                await hass.async_start()
                result = await hass.config_entries.flow.async_init(
                    "openquasar", context={"source": "user"},
                    data={"url": str(server.make_url("/")), "token": "lab-token"},
                )
                entry = result["result"]
                self.assertEqual(entry.state, ConfigEntryState.LOADED)
                await hass.async_block_till_done()
                registered = entity_registry.async_entries_for_config_entry(
                    entity_registry.async_get(hass), entry.entry_id
                )

                def states(domain):
                    return [hass.states.get(item.entity_id) for item in registered if item.domain == domain]

                players = states("media_player")
                self.assertEqual(len(players), 1)
                self.assertEqual(players[0].state, "playing")
                self.assertEqual(players[0].attributes["volume_level"], 0.25)
                self.assertEqual(len(states("binary_sensor")), 3)
                self.assertEqual([state.state for state in states("sensor")], ["2"])
                self.assertEqual(len(states("button")), 1)
                await hass.services.async_call(
                    "media_player", "volume_set",
                    {"entity_id": players[0].entity_id, "volume_level": 0.42}, blocking=True,
                )
                self.assertEqual(await asyncio.wait_for(command.get(), 3), {
                    "device_id": "lab", "service": "volume_set", "data": {"volume": 42},
                })
                snapshot["online"] = False
                await entry.runtime_data.async_refresh()
                self.assertEqual(hass.states.get(players[0].entity_id).state, "unavailable")
                self.assertTrue(await hass.config_entries.async_unload(entry.entry_id))
            finally:
                await hass.async_stop(force=True)
