pragma Singleton
import QtQuick

QtObject {
  function formatNumber(value, decimals) { return decimals === undefined ? String(value) : Number(value).toFixed(decimals) }
}
