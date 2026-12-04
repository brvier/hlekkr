package fr.rvier.hlekkr.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Button
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import fr.rvier.hlekkr.R
import fr.rvier.hlekkr.api
import fr.rvier.hlekkr.core.mobile.Core
import org.json.JSONArray

@Composable
fun DevicesScreen(core: Core, onPair: () -> Unit) {
    val devices = polled { JSONArray(core.api("GET", "/devices")).objects() }
    LazyColumn(
        Modifier.fillMaxSize(),
        contentPadding = PaddingValues(16.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        item { Text(stringResource(R.string.tab_devices), style = MaterialTheme.typography.headlineSmall) }
        item { Button(onClick = onPair) { Text(stringResource(R.string.add_device)) } }
        items(devices.orEmpty()) { d ->
            Section(d.optString("name").ifEmpty { d.optString("id").take(7) }) {
                val kind = label("trust_", d.optString("trust")) + if (d.optBoolean("hub")) " · " + stringResource(R.string.hub) else ""
                Text(kind)
                Text(
                    if (d.optBoolean("connected")) stringResource(R.string.connected_at, d.optString("address"))
                    else ago(d.optString("lastSeen"))?.let { stringResource(R.string.last_seen, it) }
                        ?: stringResource(R.string.never_seen),
                    style = MaterialTheme.typography.bodySmall,
                )
                val problem = d.optString("problem")
                if (problem.isNotEmpty()) Text(problem, color = MaterialTheme.colorScheme.error)
            }
        }
    }
}
