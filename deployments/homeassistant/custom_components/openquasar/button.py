"""Capability-backed actions for indicators without optimistic state."""

from functools import partial

from homeassistant.components.button import ButtonEntity

from .entity import OpenQuasarEntity, add_on_discovery


def candidates(device):
    caps = device.get("capabilities", {})
    if caps.get("led.rgb"):
        yield "led_off", partial(OpenQuasarButton, key="led_off", name="Turn indicator off",
                                 cap="led.rgb", action="led_set_rgb", data={"r": 0, "g": 0, "b": 0})
    if caps.get("display.text"):
        yield "display_clear", partial(OpenQuasarButton, key="display_clear", name="Clear display",
                                        cap="display.text", action="display_clear")


async def async_setup_entry(hass, entry, async_add_entities):
    add_on_discovery(entry, async_add_entities, candidates)


class OpenQuasarButton(OpenQuasarEntity, ButtonEntity):
    def __init__(self, coordinator, device, key, name, cap, action, data=None):
        super().__init__(coordinator, device, key, name)
        self.cap = cap
        self.action = action
        self.data = data

    @property
    def available(self):
        return super().available and self.caps.get(self.cap, False)

    async def async_press(self):
        await self.service(self.action, self.data)
