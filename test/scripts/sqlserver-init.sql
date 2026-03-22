-- Create database
IF NOT EXISTS (SELECT * FROM sys.databases WHERE name = 'SUPDB')
BEGIN
    CREATE DATABASE SUPDB;
END
GO

USE SUPDB;
GO

-- Create login
IF NOT EXISTS (SELECT * FROM sys.server_principals WHERE name = 'SUP')
BEGIN
    CREATE LOGIN SUP WITH PASSWORD = '1234', DEFAULT_DATABASE = SUPDB, CHECK_POLICY = OFF;
END
GO

-- Create user and grant permissions
IF NOT EXISTS (SELECT * FROM sys.database_principals WHERE name = 'SUP')
BEGIN
    CREATE USER SUP FOR LOGIN SUP;
    ALTER ROLE db_owner ADD MEMBER SUP;
END
GO

-- Create schema
IF NOT EXISTS (SELECT * FROM sys.schemas WHERE name = 'Supertrack')
BEGIN
    EXEC('CREATE SCHEMA Supertrack');
END
GO

-- Create table
IF NOT EXISTS (SELECT * FROM sysobjects WHERE name='tblReports' AND xtype='U')
BEGIN
    CREATE TABLE Supertrack.tblReports (
        TimeDate datetime NOT NULL,
        Category int NOT NULL,
        Machine int NOT NULL
    );
    -- Optional index for performance
    CREATE INDEX IX_tblReports_TimeDate ON Supertrack.tblReports (TimeDate);
END
GO