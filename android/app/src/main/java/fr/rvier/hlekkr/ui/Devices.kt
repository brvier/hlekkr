package fr.rvier.hlekkr.ui

import android.content.ClipData
import android.content.ClipboardManager
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.material3.ExtendedFloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONArray
import org.json.JSONObject

@Composable
fun DevicesScreen(core: Core, nav: Nav) {
    val ctx = LocalContext.current
    val chrome = LocalChrome.current
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    val me = polled(every = 10_000) { JSONObject(core.api("GET", "/status")) }
    Page(
        stringResource(R.string.tab_devices),
        fab = {
            ExtendedFloatingActionButton(
                onClick = { nav.open("add-device") },
                // The extended button hides its text from accessibility: the icon names it.
                icon = { Icon(Glyphs.Add, stringResource(R.string.add_device)) },
                text = { Text(stringResource(R.string.add_device)) },
            )
        },
    ) { padding ->
        LazyColumn(Modifier.fillMaxSize(), contentPadding = padding.page(), verticalArrangement = Arrangement.spacedBy(12.dp)) {
            if (me != null) {
                item {
                    Group(stringResource(R.string.this_device)) {
                        val id = me.optString("deviceId")
                        Item(
                            me.optString("name"),
                            stringResource(R.string.device_id, id.split('-').take(2).joinToString("-") + "…"),
                            icon = { Badge(Glyphs.Devices, Tone.GOOD) },
                            trailing = {
                                IconButton(onClick = {
                                    ctx.getSystemService(ClipboardManager::class.java).setPrimaryClip(ClipData.newPlainText("", id))
                                    chrome.say(ctx.getString(R.string.copied))
                                }) { Icon(Glyphs.Copy, stringResource(R.string.copy_id)) }
                            },
                        )
                    }
                }
            }
            if (devices == null) return@LazyColumn
            item {
                Group(stringResource(R.string.group_title)) {
                    if (devices.isEmpty()) Note(stringResource(R.string.group_empty))
                    devices.forEach { d -> DeviceItem(d) }
                }
            }
        }
    }
}

/** A device of the group: its name, trust, and when it was last connected. */
@Composable
fun DeviceItem(d: JSONObject) {
    val connected = d.optBoolean("connected")
    val untrusted = d.optString("trust") == "untrusted"
    val kind = listOfNotNull(
        stringResource(if (untrusted) R.string.trust_untrusted_short else R.string.trust_trusted_short),
        if (d.optBoolean("hub")) stringResource(R.string.hub) else null,
    ).joinToString(" · ")
    val seen = if (connected) stringResource(R.string.connected_now)
    else ago(d.optString("lastSeen"))?.let { stringResource(R.string.last_seen, it) } ?: stringResource(R.string.never_seen)
    val problem = d.optString("problem")
    Item(
        deviceName(d),
        listOf(kind, seen, problem).filter { it.isNotEmpty() }.joinToString("\n"),
        icon = { Badge(if (untrusted) Glyphs.Lock else Glyphs.Devices, if (connected) Tone.GOOD else Tone.IDLE) },
        supportingColor = if (problem.isNotEmpty()) MaterialTheme.colorScheme.error else MaterialTheme.colorScheme.onSurfaceVariant,
    )
}
