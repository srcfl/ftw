#!/usr/bin/env swift
// Sends a command to a test box beside this Mac over Bluetooth, so a box with
// no network is still in reach. The box runs ftw-testbox-ble, which
// scripts/testbox.sh install puts there; no release box has it.
//
//   swift scripts/testbox-ble.swift reset              factory reset, Wi-Fi back
//   swift scripts/testbox-ble.swift offline [minutes]  take its Wi-Fi away (10)
//   swift scripts/testbox-ble.swift online             give it its Wi-Fi back
//   ... --box FTW-D482                                 with more than one box near
//
// It finds the box by the setup service Core puts on the air, as the app
// does, connects without pairing, writes the command and reads the box's
// word on it until the command is done. macOS asks once whether the app
// this runs in (Terminal) may use Bluetooth.
import CoreBluetooth
import Foundation

let setupService = CBUUID(string: "7B1F0001-6C5E-4F2A-9D3B-F7A2E5C40B17")
let testboxService = CBUUID(string: "7B1F00F0-6C5E-4F2A-9D3B-F7A2E5C40B17")
let controlUUID = CBUUID(string: "7B1F00F1-6C5E-4F2A-9D3B-F7A2E5C40B17")
let statusUUID = CBUUID(string: "7B1F00F2-6C5E-4F2A-9D3B-F7A2E5C40B17")

func fail(_ words: String, _ code: Int32 = 1) -> Never {
    FileHandle.standardError.write(Data("testbox-ble: \(words)\n".utf8))
    exit(code)
}

var words = Array(CommandLine.arguments.dropFirst())
var wanted: String?
if let at = words.firstIndex(of: "--box") {
    guard at + 1 < words.count else { fail("--box takes a box's name", 2) }
    wanted = words[at + 1].uppercased()
    words.removeSubrange(at...(at + 1))
}
guard let verb = words.first, ["reset", "offline", "online"].contains(verb), words.count <= 2,
      verb == "offline" || words.count == 1 else {
    fail("say reset, offline [minutes] or online", 2)
}
if words.count == 2, Int(words[1]).map({ (1...240).contains($0) }) != true {
    fail("offline takes 1 to 240 minutes", 2)
}
let command = words.joined(separator: " ")

final class Courier: NSObject, CBCentralManagerDelegate, CBPeripheralDelegate {
    private var central: CBCentralManager!
    private var boxes: [UUID: (CBPeripheral, String)] = [:]
    private var box: CBPeripheral?
    private var control: CBCharacteristic?
    private var status: CBCharacteristic?
    private var before: String?
    private var written = false
    private var last = ""

    func start() {
        central = CBCentralManager(delegate: self, queue: nil)
        // Ten seconds to see the boxes around, then the choice.
        DispatchQueue.main.asyncAfter(deadline: .now() + 10) { self.choose() }
        // Long enough for a reset, which waits for FTW Cloud and Core.
        DispatchQueue.main.asyncAfter(deadline: .now() + 300) { fail("no answer from the box within five minutes") }
    }

    func centralManagerDidUpdateState(_ central: CBCentralManager) {
        switch central.state {
        case .poweredOn:
            print("Looking for a test box beside this Mac…")
            central.scanForPeripherals(withServices: [setupService])
        case .unauthorized:
            fail("this app may not use Bluetooth: System Settings > Privacy & Security > Bluetooth")
        case .poweredOff:
            fail("Bluetooth is off on this Mac")
        case .unsupported:
            fail("this Mac has no Bluetooth LE")
        default:
            break
        }
    }

    func centralManager(_ central: CBCentralManager, didDiscover peripheral: CBPeripheral,
                        advertisementData: [String: Any], rssi: NSNumber) {
        let name = advertisementData[CBAdvertisementDataLocalNameKey] as? String ?? peripheral.name ?? "?"
        if boxes[peripheral.identifier] == nil { print("  \(name)  (\(rssi) dBm)") }
        boxes[peripheral.identifier] = (peripheral, name)
        if let wanted, name.uppercased().hasPrefix(wanted) { choose() }
    }

    private func choose() {
        guard box == nil else { return }
        central.stopScan()
        let near = boxes.values.filter { wanted == nil || $0.1.uppercased().hasPrefix(wanted!) }
        guard let first = near.first else { fail("no test box found nearby") }
        guard near.count == 1 else {
            fail("more than one box: name one with --box (\(near.map(\.1).sorted().joined(separator: ", ")))", 2)
        }
        box = first.0
        print("Connecting to \(first.1)…")
        first.0.delegate = self
        central.connect(first.0)
    }

    func centralManager(_ central: CBCentralManager, didConnect peripheral: CBPeripheral) {
        peripheral.discoverServices([testboxService])
    }

    func centralManager(_ central: CBCentralManager, didFailToConnect peripheral: CBPeripheral, error: Error?) {
        fail("could not connect: \(error?.localizedDescription ?? "no reason")")
    }

    func centralManager(_ central: CBCentralManager, didDisconnectPeripheral peripheral: CBPeripheral, error: Error?) {
        fail("the box went away: \(error?.localizedDescription ?? "disconnected")")
    }

    func peripheral(_ peripheral: CBPeripheral, didDiscoverServices error: Error?) {
        guard let service = peripheral.services?.first(where: { $0.uuid == testboxService }) else {
            fail("this box has no test box service: run scripts/testbox.sh <host> install on it")
        }
        peripheral.discoverCharacteristics([controlUUID, statusUUID], for: service)
    }

    func peripheral(_ peripheral: CBPeripheral, didDiscoverCharacteristicsFor service: CBService, error: Error?) {
        control = service.characteristics?.first { $0.uuid == controlUUID }
        status = service.characteristics?.first { $0.uuid == statusUUID }
        guard let status, control != nil else { fail("the test box service is incomplete") }
        peripheral.readValue(for: status)
    }

    func peripheral(_ peripheral: CBPeripheral, didUpdateValueFor characteristic: CBCharacteristic, error: Error?) {
        if let error { fail("reading the box: \(error.localizedDescription)") }
        let said = String(decoding: characteristic.value ?? Data(), as: UTF8.self)
        guard written else {
            before = said
            print("Sending \(command).")
            peripheral.writeValue(Data(command.utf8), for: control!, type: .withResponse)
            return
        }
        if said != last, said != before {
            print("  \(said)")
            last = said
        }
        let verb = command.split(separator: " ")[0]
        if said != before, !said.hasSuffix("(running)") {
            if said.contains("\(verb): done") {
                central.cancelPeripheralConnection(peripheral)
                exit(0)
            }
            if said.contains("\(verb): failed") || said.contains("refused") {
                fail("the box said no")
            }
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + 2) { peripheral.readValue(for: characteristic) }
    }

    func peripheral(_ peripheral: CBPeripheral, didWriteValueFor characteristic: CBCharacteristic, error: Error?) {
        if let error { fail("the box refused \(command): \(error.localizedDescription)") }
        written = true
        peripheral.readValue(for: status!)
    }
}

let courier = Courier()
courier.start()
RunLoop.main.run()
