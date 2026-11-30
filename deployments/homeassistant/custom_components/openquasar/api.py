"""Transport for the OpenQuasar Home Assistant REST and SSE routes."""

import asyncio
import ipaddress

from aiohttp import ClientError, ClientTimeout
from yarl import URL

DISCOVERY = "/api/v1/integrations/homeassistant"
REFRESH_EVENTS = {"snapshot", "resync", "device.online", "device.offline", "state.updated"}


def normalize_url(value: str) -> str:
    url = URL(value.strip())
    if not url.host or url.user is not None or url.query_string or url.fragment:
        raise ValueError("invalid server URL")
    if url.scheme != "https":
        if url.scheme != "http" or not ipaddress.ip_address(url.host).is_loopback:
            raise ValueError("HTTPS or a loopback IP is required")
    return str(url).rstrip("/")


class OpenQuasarAPI:
    def __init__(self, session, url, token):
        self.session = session
        self.url = normalize_url(url)
        self.headers = {"Authorization": f"Bearer {token}"}

    async def snapshot(self):
        async with self.session.get(
            self.url + DISCOVERY, headers=self.headers, allow_redirects=False,
            timeout=ClientTimeout(total=10),
        ) as response:
            response.raise_for_status()
            if response.status != 200:
                raise ValueError("unexpected OpenQuasar discovery status")
            data = await response.json()
        if (not isinstance(data, dict) or data.get("integration") != "openquasar_rest"
                or not isinstance(data.get("devices"), list)):
            raise ValueError("invalid OpenQuasar discovery response")
        try:
            return {device["id"]: device for device in data["devices"]}
        except (KeyError, TypeError) as exc:
            raise ValueError("invalid OpenQuasar device descriptor") from exc

    async def service(self, device_id, service, data=None):
        async with self.session.post(
            self.url + DISCOVERY + "/services", headers=self.headers, allow_redirects=False,
            json={"device_id": device_id, "service": service, "data": data or {}},
            timeout=ClientTimeout(total=15),
        ) as response:
            response.raise_for_status()
            if response.status != 200:
                raise ValueError("unexpected OpenQuasar command status")
            result = await response.json()
        if not isinstance(result, dict) or result.get("status") != "ok":
            raise ValueError("OpenQuasar rejected the command")

    async def watch(self, refresh):
        while True:
            try:
                async with self.session.get(
                    self.url + DISCOVERY + "/events", headers=self.headers,
                    allow_redirects=False, timeout=ClientTimeout(connect=10, sock_read=45),
                ) as response:
                    response.raise_for_status()
                    if response.status != 200 or response.content_type != "text/event-stream":
                        raise ValueError("invalid OpenQuasar event stream")
                    event = None
                    async for line in response.content:
                        if line.startswith(b"event:"):
                            event = line[6:].strip().decode("ascii", errors="replace")
                        elif not line.strip():
                            if event in REFRESH_EVENTS:
                                await refresh()
                            event = None
            except (ClientError, ValueError, TimeoutError):
                # A periodic coordinator refresh still reports availability.
                pass
            await asyncio.sleep(5)
