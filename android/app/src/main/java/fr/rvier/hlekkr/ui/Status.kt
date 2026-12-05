package fr.rvier.hlekkr.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.Scheduler
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import kotlinx.coroutines.launch
import org.json.JSONArray
import org.json.JSONObject

@Composable
fun StatusScreen(core: Core, onPair: () -> Unit, onOpenFolder: (String) -> Unit, onAccept: (String) -> Unit) {
    val ctx = LocalContext.current
    val scope = rememberCoroutineScope()
    var error by remember { mutableStateOf<String?>(null) }
    val st = polled { JSONObject(core.api("GET", "/status")) }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { Text(stringResource(R.string.app_name), style = MaterialTheme.typography.headlineSmall) }
        if (st == null) {
            item { Text(stringResource(R.string.loading)) }
            return@LazyColumn
        }
        item {
            Section(label("state_", st.optString("state"))) {
                Text(st.optString("name"))
                Text(stringResource(R.string.connected_devices, st.optInt("connected"), st.optInt("devices")))
                val net = st.optString("network")
                if (net.isNotEmpty()) Text(label("network_", net))
                Button(onClick = { Scheduler.syncNow(ctx) }) { Text(stringResource(R.string.sync_now)) }
            }
        }
        val problems = st.optJSONArray("problems")?.objects().orEmpty()
        items(problems) { p ->
            // Another device's problem (a hub without a screen, say): its
            // name, and when it made its list.
            val source = p.optString("source")
            val title = label("problem_", p.optString("kind"))
            Section(if (source.isNotEmpty()) p.optString("sourceName").ifEmpty { source.take(7) } + " · " + title else title) {
                val place = listOf(p.optString("folder"), p.optString("name")).filter { it.isNotEmpty() }.joinToString(" · ")
                if (place.isNotEmpty()) Text(place, style = MaterialTheme.typography.labelMedium)
                Text(p.optString("message"), style = MaterialTheme.typography.bodySmall)
                if (source.isNotEmpty()) {
                    ago(p.optString("reported"))?.let {
                        Text(stringResource(R.string.reported, it), style = MaterialTheme.typography.bodySmall)
                    }
                }
                val folder = p.optString("folder")
                if (source.isEmpty() && folder.isNotEmpty() && p.optString("action") in setOf("rescan", "confirm-deletions", "resolve-conflict")) {
                    OutlinedButton(onClick = { onOpenFolder(folder) }) { Text(stringResource(R.string.open_folder)) }
                }
                if (p.optString("action") == "dismiss") {
                    OutlinedButton(onClick = {
                        scope.launch {
                            runCatching {
                                core.api("POST", "/problems/dismiss", JSONObject().put("kind", p.optString("kind"))
                                    .put("folder", p.optString("folder")).put("device", p.optString("device"))
                                    .put("source", source))
                            }.onFailure { error = it.message }
                        }
                    }) { Text(stringResource(R.string.dismiss)) }
                }
            }
        }
        val offered = st.optJSONArray("offered")?.objects().orEmpty()
        items(offered) { o ->
            val name = o.optString("label").ifEmpty { o.optString("id") }
            Section(stringResource(R.string.offered_folder, name)) {
                Button(onClick = { onAccept(o.optString("id")) }) { Text(stringResource(R.string.accept)) }
            }
        }
        if (st.optInt("devices") == 0) {
            item {
                Section(stringResource(R.string.no_device)) {
                    Button(onClick = onPair) { Text(stringResource(R.string.add_device)) }
                }
            }
        }
        item { ErrorText(error) }
        item {
            SelectionContainer {
                Text(st.optString("deviceId"), fontFamily = FontFamily.Monospace, style = MaterialTheme.typography.bodySmall)
            }
            Text(stringResource(R.string.version, st.optString("version")), style = MaterialTheme.typography.bodySmall)
        }
    }
}
