package modbus

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/srcfl/ftw/go/internal/drivers"
)

// Solarman V5 is how the Wi-Fi loggers in Deye's microinverters, and in the
// sticks many other inverters have, speak on port 8899: a Modbus RTU frame in
// an envelope that names the logger's serial number. Everything in the
// envelope is little endian. There is no vendor document; this follows
// https://pysolarmanv5.readthedocs.io/en/latest/solarmanv5_protocol.html.
const (
	solarmanStart        byte = 0xA5
	solarmanEnd          byte = 0x15
	solarmanRequest           = 0x4510
	solarmanResponse          = 0x1510
	solarmanHeaderLen         = 11
	solarmanTrailerLen        = 2
	solarmanRequestMeta       = 15
	solarmanResponseMeta      = 14
	// The longest RTU frame is 256 bytes. What a logger says of its own
	// accord, which is read and passed over, can be longer.
	solarmanMaxPayload = 1024
)

// errSolarmanReadOnly is the answer to every write. The envelope has been
// tried for reading only, so nothing else leaves this link, whatever a
// driver may write elsewhere.
var errSolarmanReadOnly = errors.New("modbus over a Solarman logger only reads")

// solarmanRoundTrip is roundTrip through a Solarman logger.
func (c *tcpClient) solarmanRoundTrip(unitID uint8, pdu []byte) ([]byte, error) {
	if pdu[0] != modbusReadHoldingRegisters && pdu[0] != modbusReadInputRegisters {
		return nil, errSolarmanReadOnly
	}
	c.txID++
	sequence := byte(c.txID)
	_ = c.conn.SetDeadline(time.Now().Add(c.timeout))
	if _, err := c.conn.Write(solarmanFrame(c.solarmanSerial, sequence, unitID, pdu)); err != nil {
		return nil, err
	}
	for {
		control, gotSequence, serial, payload, err := readSolarmanFrame(c.conn)
		if err != nil {
			return nil, err
		}
		// The logger also sends its own reports and heartbeats here, and
		// may still owe the answer to a request that timed out.
		if control != solarmanResponse || gotSequence != sequence {
			continue
		}
		if serial != c.solarmanSerial {
			return nil, fmt.Errorf("%w: another Solarman logger answered", drivers.ErrModbusTransport)
		}
		return solarmanResponsePDU(payload, unitID, pdu[0])
	}
}

func solarmanFrame(serial uint32, sequence byte, unitID uint8, pdu []byte) []byte {
	rtu := append([]byte{unitID}, pdu...)
	rtu = binary.LittleEndian.AppendUint16(rtu, crc16(rtu))

	frame := make([]byte, 0, solarmanHeaderLen+solarmanRequestMeta+len(rtu)+solarmanTrailerLen)
	frame = append(frame, solarmanStart)
	frame = binary.LittleEndian.AppendUint16(frame, uint16(solarmanRequestMeta+len(rtu)))
	frame = binary.LittleEndian.AppendUint16(frame, solarmanRequest)
	frame = append(frame, sequence, 0)
	frame = binary.LittleEndian.AppendUint32(frame, serial)
	frame = append(frame, 0x02) // to the inverter, not the logger
	frame = append(frame, make([]byte, solarmanRequestMeta-1)...)
	frame = append(frame, rtu...)
	return append(frame, solarmanChecksum(frame), solarmanEnd)
}

// readSolarmanFrame reads one whole frame. A frame that does not add up is a
// transport failure: the next one can only be found on a new connection.
func readSolarmanFrame(r io.Reader) (control uint16, sequence byte, serial uint32, payload []byte, err error) {
	frame := make([]byte, solarmanHeaderLen)
	if _, err = io.ReadFull(r, frame); err != nil {
		return
	}
	length := int(binary.LittleEndian.Uint16(frame[1:3]))
	if frame[0] != solarmanStart || length > solarmanMaxPayload {
		err = fmt.Errorf("%w: not a Solarman frame", drivers.ErrModbusTransport)
		return
	}
	frame = append(frame, make([]byte, length+solarmanTrailerLen)...)
	if _, err = io.ReadFull(r, frame[solarmanHeaderLen:]); err != nil {
		return
	}
	body := frame[:len(frame)-solarmanTrailerLen]
	if frame[len(frame)-1] != solarmanEnd || frame[len(frame)-2] != solarmanChecksum(body) {
		err = fmt.Errorf("%w: Solarman frame with a wrong checksum", drivers.ErrModbusTransport)
		return
	}
	return binary.LittleEndian.Uint16(frame[3:5]), frame[5], binary.LittleEndian.Uint32(frame[7:11]), body[solarmanHeaderLen:], nil
}

// solarmanResponsePDU takes the Modbus answer out of a response's payload.
func solarmanResponsePDU(payload []byte, unitID uint8, function byte) ([]byte, error) {
	// A logger whose inverter does not answer sends a few bytes of its own
	// in place of a Modbus frame. The shortest real one, an exception, is
	// five bytes long.
	if len(payload) < solarmanResponseMeta+5 {
		return nil, fmt.Errorf("%w: the Solarman logger got no answer from its inverter", drivers.ErrModbusTransport)
	}
	rtu := payload[solarmanResponseMeta:]
	if rtu[0] != unitID {
		return nil, fmt.Errorf("%w: modbus unit id mismatch: got %d want %d", drivers.ErrModbusTransport, rtu[0], unitID)
	}
	size := 5
	switch rtu[1] {
	case function:
		size = 5 + int(rtu[2])
	case function | 0x80:
	default:
		return nil, fmt.Errorf("%w: modbus response function mismatch", drivers.ErrModbusTransport)
	}
	// Deye's loggers add two bytes of zero after the frame, so it is its own
	// length that counts, not the payload's.
	if len(rtu) < size || binary.LittleEndian.Uint16(rtu[size-2:size]) != crc16(rtu[:size-2]) {
		return nil, fmt.Errorf("%w: modbus frame with a wrong checksum", drivers.ErrModbusTransport)
	}
	return rtu[1 : size-2], nil
}

// solarmanChecksum is the sum of every byte after the start byte.
func solarmanChecksum(frame []byte) byte {
	var sum byte
	for _, b := range frame[1:] {
		sum += b
	}
	return sum
}

// crc16 is the checksum of a Modbus RTU frame.
func crc16(frame []byte) uint16 {
	crc := uint16(0xFFFF)
	for _, b := range frame {
		crc ^= uint16(b)
		for range 8 {
			if crc&1 != 0 {
				crc = crc>>1 ^ 0xA001
			} else {
				crc >>= 1
			}
		}
	}
	return crc
}
